package toxin

import (
	"context"
	"strings"

	"github.com/shakefu/toxin/internal/etcd"
)

// Watch starts the watcher that keeps the cache synchronized with etcd
// changes under the prefix. Events for a key a config file supplies leave
// the config-file value in place. At most one watcher runs per config; with
// caching disabled watching is skipped with a warning. Without configured
// etcd, watching is skipped silently. The watcher stops when the config is
// closed.
func (c *Config) Watch() {
	if c.client == nil {
		return
	}
	if !c.cacheOn {
		c.log.Warnf("Cache not enabled, skipping watch...")
		return
	}
	c.watchOnce.Do(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.watcher = c.client.Watch(context.Background(), c.prefix, etcd.WithCreatedEvents())
		go c.watchLoop(c.watcher)
	})
}

// watchLoop applies watch events to the cache until the watcher stops.
// The keys the events of one watch response changed are collected and
// reported to the OnChange callbacks as one batch once the response's last
// event is applied; the callbacks never run on this goroutine.
func (c *Config) watchLoop(w *etcd.Watcher) {
	changed := map[string]struct{}{}
	flush := func() {
		if len(changed) == 0 {
			return
		}
		keys := make([]string, 0, len(changed))
		for k := range changed {
			keys = append(keys, k)
		}
		clear(changed)
		c.notify(keys)
	}
	collect := func(keys []string) {
		for _, k := range keys {
			changed[k] = struct{}{}
		}
	}
	created := false
	for ev := range w.Events() {
		switch ev.Kind {
		case etcd.EventSet:
			if key, ok := c.stripKey(ev.Key); ok {
				if !c.caseSensitive {
					key = strings.ToLower(key)
				}
				collect(c.storeWatched(key, etcd.DecodeValue(ev.Value)))
			}
		case etcd.EventDelete:
			if key, ok := c.stripKey(ev.Key); ok {
				if !c.caseSensitive {
					key = strings.ToLower(key)
				}
				collect(c.dropWatched(key))
			}
		case etcd.EventDeleteDir:
			// A directory delete names the watched root, covering the
			// whole namespace.
			if c.allowClear {
				collect(c.emptyCacheKeepingFiles())
			}
		case etcd.EventReconnect:
			// A signal, not a data event.
		case etcd.EventCreated:
			// A re-created watch starts from the current revision and
			// misses what changed while it was down; the first creation
			// misses what a failed initial load never read. Either way
			// the cache is resynchronized from a fresh dump.
			if created || c.loadPending() {
				collect(c.resync())
			}
			created = true
		}
		if ev.Last {
			flush()
		}
	}
	flush()
}

// storeWatched stores a watched value unless a config file supplies the
// key: config files outrank the etcd namespace. It returns the keys whose
// values changed, for the caller to report.
func (c *Config) storeWatched(key string, value any) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mutateLocked([]string{key}, func() { c.storeWatchedLocked(key, value) })
}

// storeWatchedLocked performs storeWatched's write. The caller holds c.mu.
func (c *Config) storeWatchedLocked(key string, value any) {
	if _, explicit := c.explicitKeys[key]; !explicit {
		c.backing[key] = value
	}
	if !c.isFileOverride(key) {
		c.cache[key] = value
		delete(c.staleFileValues, key)
		delete(c.defaultKeys, key)
	}
}

// dropWatched drops a watched key unless a config file supplies it. It
// returns the keys whose values changed, for the caller to report.
func (c *Config) dropWatched(key string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mutateLocked([]string{key}, func() {
		if _, explicit := c.explicitKeys[key]; !explicit {
			delete(c.backing, key)
		}
		if !c.isFileOverride(key) {
			delete(c.cache, key)
			delete(c.staleFileValues, key)
			delete(c.defaultKeys, key)
		}
	})
}

// emptyCacheKeepingFiles empties the cache, then restores the active
// config-file values and the explicit overrides of them, which no etcd
// delete removes. It returns the keys whose values changed, for the caller
// to report.
func (c *Config) emptyCacheKeepingFiles() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mutateLocked(nil, c.emptyCacheKeepingFilesLocked)
}

// emptyCacheKeepingFilesLocked performs emptyCacheKeepingFiles. The caller
// holds c.mu.
func (c *Config) emptyCacheKeepingFilesLocked() {
	explicit := make(map[string]any, len(c.explicitKeys))
	for k := range c.explicitKeys {
		if v, ok := c.cache[k]; ok {
			explicit[k] = v
		}
	}
	c.cache = make(map[string]any, len(c.fileOverrides))
	c.backing = make(map[string]any, len(explicit))
	for k, v := range c.fileOverrides {
		c.cache[k] = v
	}
	// An explicit override outranks the files and stays, as it does over
	// any other watch event.
	for k, v := range explicit {
		c.cache[k] = v
		c.backing[k] = v
	}
	c.staleFileValues = nil
	c.defaultKeys = nil
}

// Close stops the config's watcher and its background retries without
// closing the cluster connection the config shares with its relatives. A
// retry attempt already in flight finishes first. It succeeds when called
// twice.
func (c *Config) Close() error {
	c.mu.Lock()
	w := c.watcher
	if !c.isClosedLocked() {
		close(c.doneLocked())
	}
	c.mu.Unlock()
	if w != nil {
		w.Stop()
	}
	return nil
}
