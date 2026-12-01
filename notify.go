package toxin

import (
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
)

// maxBackgroundFetches bounds the concurrent etcd reads Lookup misses
// schedule for one Config.
const maxBackgroundFetches = 4

// Lookup returns the cached value of the setting key, reporting whether
// the cache holds it. It does no network I/O, never blocks on etcd, and
// never stores anything in the cache. The key is lowercased unless case
// sensitivity is enabled.
//
// A default that Get stored for an unset key is not a value: Lookup
// reports it as absent. With caching disabled Lookup always reports the
// key absent.
//
// With etcd configured, a miss schedules one background read of the key
// (the key itself, then the inherited chain), deduplicated per key and
// bounded per Config. A value found is stored in the cache and reported to
// the OnChange callbacks; a key etcd does not hold is remembered as absent,
// so later misses do not read it again until the next load, Clear or a
// change to that key. A failed read is not remembered and the next miss
// retries it.
//
// Lookup and OnChange satisfy a source interface of the shape
// { Lookup(string) (any, bool); OnChange(func([]string)) func() }, so a
// Config can serve as the dynamic layer of another configuration system.
func (c *Config) Lookup(key string) (value any, ok bool) {
	if !c.cacheOn {
		return nil, false
	}
	k := c.coerceKey(key)
	c.mu.Lock()
	if v, found := c.cache[k]; found {
		_, isDefault := c.defaultKeys[k]
		c.mu.Unlock()
		if isDefault {
			// Get already found the key unset; no fetch.
			return nil, false
		}
		return v, true
	}
	fetch := false
	if c.client != nil {
		_, inflight := c.inflight[k]
		_, missing := c.missing[k]
		if !inflight && !missing {
			if c.inflight == nil {
				c.inflight = map[string]bool{}
			}
			c.inflight[k] = false
			if c.fetchSem == nil {
				c.fetchSem = make(chan struct{}, maxBackgroundFetches)
			}
			fetch = true
		}
	}
	sem := c.fetchSem
	c.mu.Unlock()
	if fetch {
		go c.fetchMissing(k, sem)
	}
	return nil, false
}

// fetchMissing reads a key a Lookup missed and stores what it finds,
// unless the key changed in the cache while the read was in flight: then
// the result may be stale and is dropped, and the next miss reads again.
func (c *Config) fetchMissing(key string, sem chan struct{}) {
	sem <- struct{}{}
	v, found, err := c.lookup(key, callConfig{allowInherited: true})
	<-sem

	c.mu.Lock()
	dirty := c.inflight[key]
	delete(c.inflight, key)
	if err != nil {
		c.mu.Unlock()
		c.log.Debugf("Background fetch of %s failed: %v", key, err)
		return
	}
	if dirty {
		c.mu.Unlock()
		return
	}
	if !found {
		if c.missing == nil {
			c.missing = map[string]struct{}{}
		}
		c.missing[key] = struct{}{}
		c.mu.Unlock()
		return
	}
	changed := c.mutateLocked([]string{key}, func() {
		if _, exists := c.cache[key]; exists {
			return
		}
		c.cache[key] = v
		if _, hasBacking := c.backing[key]; !hasBacking && !c.isFileOverride(key) {
			c.backing[key] = v
		}
	})
	c.mu.Unlock()
	c.notify(changed)
}

// OnChange registers fn to be called after the cache changes, with the
// keys whose values were added, changed or removed, sorted. Only keys
// whose value as Lookup reports it actually changed are passed: a write of
// an equal value, or a default stored by Get, calls nothing. It returns a
// function that unregisters fn; calling it again does nothing.
//
// Callbacks run on a dispatcher goroutine, never on the goroutine that
// changed the cache and never while the Config holds its lock, so a
// callback may call Lookup, Get or any other method. The changes of one
// watch response, one Load or Reload, one Set and one Clear are reported
// in one call. Callbacks run one at a time, in registration order for each
// call; when callbacks fall behind, pending changes coalesce into the next
// call, so a call may cover several cache changes. When a callback runs,
// the cache already holds the changes it is told about; Lookup returns the
// current value, which may be newer still. After cancel returns, fn is not
// called again, though a call already in progress finishes. A callback
// that panics is recovered and logged at the critical level; it stays
// registered, and the other callbacks, the watcher and the cache are
// unaffected. A slow callback delays the callbacks after it, never the
// watcher or the writers.
func (c *Config) OnChange(fn func(keys []string)) (cancel func()) {
	if fn == nil {
		return func() {}
	}
	s := &subscriber{fn: fn}
	n := &c.notifier
	n.mu.Lock()
	n.subs = append(n.subs, s)
	n.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.canceled.Store(true)
			n.mu.Lock()
			defer n.mu.Unlock()
			for i, cur := range n.subs {
				if cur == s {
					n.subs = append(n.subs[:i:i], n.subs[i+1:]...)
					break
				}
			}
		})
	}
}

// subscriber is one OnChange registration.
type subscriber struct {
	fn       func(keys []string)
	canceled atomic.Bool
}

// notifier queues changed keys and runs the OnChange callbacks on a
// dispatcher goroutine that exists only while there is work.
type notifier struct {
	mu      sync.Mutex
	subs    []*subscriber
	pending map[string]struct{}
	running bool
}

// active reports whether any callback is registered.
func (n *notifier) active() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.subs) > 0
}

// notify queues changed keys for the callbacks and starts the dispatcher
// when it is not running. It never blocks on a callback, so it may be
// called with c.mu held.
func (c *Config) notify(keys []string) {
	if len(keys) == 0 {
		return
	}
	n := &c.notifier
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.subs) == 0 {
		return
	}
	if n.pending == nil {
		n.pending = map[string]struct{}{}
	}
	for _, k := range keys {
		n.pending[k] = struct{}{}
	}
	if !n.running {
		n.running = true
		go c.dispatch()
	}
}

// dispatch delivers pending changes until none remain, then exits.
func (c *Config) dispatch() {
	n := &c.notifier
	for {
		n.mu.Lock()
		if len(n.pending) == 0 {
			n.running = false
			n.mu.Unlock()
			return
		}
		keys := make([]string, 0, len(n.pending))
		for k := range n.pending {
			keys = append(keys, k)
		}
		n.pending = nil
		subs := append([]*subscriber(nil), n.subs...)
		n.mu.Unlock()

		sort.Strings(keys)
		for _, s := range subs {
			if s.canceled.Load() {
				continue
			}
			// Each callback gets its own copy, so one cannot alter what
			// the next sees.
			c.call(s.fn, append([]string(nil), keys...))
		}
	}
}

// call runs one callback, recovering and logging a panic.
func (c *Config) call(fn func([]string), keys []string) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Criticalf("OnChange callback panicked: %v", r)
		}
	}()
	fn(keys)
}

// visible returns a key's value as Lookup reports it. The caller holds
// c.mu.
func (c *Config) visible(key string) (any, bool) {
	v, ok := c.cache[key]
	if !ok {
		return nil, false
	}
	if _, isDefault := c.defaultKeys[key]; isDefault {
		return nil, false
	}
	return v, true
}

// mutateLocked applies a cache mutation and returns the keys whose
// Lookup-visible value it changed. keys names every key fn may touch; nil
// means fn may touch any key, as a load or clear does. It also maintains
// the background-fetch bookkeeping: touched keys are no longer known
// absent, and an in-flight fetch of a touched key is marked stale. The
// caller holds c.mu and passes the result to notify.
func (c *Config) mutateLocked(keys []string, fn func()) []string {
	if keys == nil {
		for k := range c.inflight {
			c.inflight[k] = true
		}
		c.missing = nil
	} else {
		for _, k := range keys {
			if _, ok := c.inflight[k]; ok {
				c.inflight[k] = true
			}
			delete(c.missing, k)
		}
	}

	if !c.notifier.active() {
		fn()
		return nil
	}

	if keys != nil {
		type state struct {
			v  any
			ok bool
		}
		before := make([]state, len(keys))
		for i, k := range keys {
			before[i].v, before[i].ok = c.visible(k)
		}
		fn()
		var changed []string
		for i, k := range keys {
			v, ok := c.visible(k)
			if ok != before[i].ok || (ok && !reflect.DeepEqual(v, before[i].v)) {
				changed = append(changed, k)
			}
		}
		return changed
	}

	before := make(map[string]any, len(c.cache))
	for k := range c.cache {
		if v, ok := c.visible(k); ok {
			before[k] = v
		}
	}
	fn()
	var changed []string
	for k := range c.cache {
		v, ok := c.visible(k)
		old, had := before[k]
		switch {
		case ok && !had:
			changed = append(changed, k)
		case ok && had && !reflect.DeepEqual(v, old):
			changed = append(changed, k)
		case !ok && had:
			changed = append(changed, k)
		}
		delete(before, k)
	}
	// Whatever is left was visible before and is gone from the cache.
	for k := range before {
		changed = append(changed, k)
	}
	return changed
}

// mutate locks c.mu, applies a cache mutation through mutateLocked, and
// reports the changed keys to the OnChange callbacks.
func (c *Config) mutate(keys []string, fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notify(c.mutateLocked(keys, fn))
}

// Lookup returns the cached value of the setting key on the process-wide
// Config, reporting whether the cache holds it; it reports the key absent
// when the shared instance cannot be constructed. See Config.Lookup.
func Lookup(key string) (value any, ok bool) {
	c, err := defaultConfig()
	if err != nil {
		return nil, false
	}
	return c.Lookup(key)
}

// OnChange registers fn for cache changes on the process-wide Config and
// returns a function that unregisters it. When the shared instance cannot
// be constructed, fn is never called and the returned function does
// nothing. See Config.OnChange.
func OnChange(fn func(keys []string)) (cancel func()) {
	c, err := defaultConfig()
	if err != nil {
		return func() {}
	}
	return c.OnChange(fn)
}
