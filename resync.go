package toxin

import (
	"time"

	"github.com/shakefu/toxin/internal/etcd"
)

// The backoff between background retries of a failed etcd load or watch
// resynchronization: the first retry waits retryMinDelay, each later one
// twice as long, capped at retryMaxDelay.
const (
	retryMinDelay = 500 * time.Millisecond
	retryMaxDelay = 30 * time.Second
)

// retryTask tracks one kind of background retry. pending is set while the
// work has not succeeded since it last failed; running is set while a
// retry goroutine exists. Guarded by Config.mu.
type retryTask struct {
	pending bool
	running bool
}

// done returns a channel closed by Close. The caller holds c.mu.
func (c *Config) doneLocked() chan struct{} {
	if c.closed == nil {
		c.closed = make(chan struct{})
	}
	return c.closed
}

// isClosedLocked reports whether Close was called. The caller holds c.mu.
func (c *Config) isClosedLocked() bool {
	select {
	case <-c.doneLocked():
		return true
	default:
		return false
	}
}

// retryLater marks t pending and, unless a retry goroutine already runs or
// the config is closed, starts one that calls attempt with backoff until t
// is no longer pending (attempt, or other work, cleared it) or the config
// is closed.
func (c *Config) retryLater(t *retryTask, what string, attempt func() error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t.pending = true
	if t.running || c.isClosedLocked() {
		return
	}
	t.running = true
	done := c.doneLocked()
	c.bg.Add(1)
	go c.retryLoop(t, what, attempt, done)
}

// retryLoop runs the background retries of retryLater.
func (c *Config) retryLoop(t *retryTask, what string, attempt func() error, done chan struct{}) {
	defer c.bg.Done()
	stop := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !t.pending {
			t.running = false
			return true
		}
		return false
	}
	delay := retryMinDelay
	for {
		timer := time.NewTimer(delay)
		select {
		case <-done:
			timer.Stop()
			c.mu.Lock()
			t.running = false
			c.mu.Unlock()
			return
		case <-timer.C:
		}
		if stop() {
			return
		}
		if err := attempt(); err != nil {
			c.log.Debugf("Background %s retry failed: %v", what, err)
		}
		if stop() {
			return
		}
		delay = min(delay*2, retryMaxDelay)
	}
}

// etcdLoadFailed schedules background retries of a load whose etcd read
// failed, so values etcd already holds reach the cache, and the OnChange
// callbacks, once etcd answers. A later successful etcd load, by the retry
// or by the caller, ends the retries.
func (c *Config) etcdLoadFailed(o callConfig, clear bool) {
	c.retryLater(&c.loadRetry, "load", func() error {
		_, err := c.load(o, clear)
		return err
	})
}

// etcdLoadSucceeded records a load that read etcd, ending load retries.
func (c *Config) etcdLoadSucceeded() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadRetry.pending = false
}

// loadPending reports whether a failed etcd load awaits a successful one.
func (c *Config) loadPending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadRetry.pending
}

// resync replaces the etcd-derived cache contents with a fresh dump of the
// namespace, as though the watcher had seen the whole namespace deleted
// and every current key put: config-file values and explicit overrides of
// them stay, Get defaults and in-process cache-only writes are dropped. It
// returns the keys whose values changed, for the caller to report. On a
// failed read it changes nothing, schedules background retries and returns
// no keys; the retry reports its own changes.
func (c *Config) resync() []string {
	keys, err := c.resyncOnce()
	if err != nil {
		c.log.Warnf("Watch resynchronization failed: %v", err)
		c.retryLater(&c.resyncRetry, "resync", func() error {
			keys, err := c.resyncOnce()
			c.notify(keys)
			return err
		})
		return nil
	}
	return keys
}

// resyncOnce performs one resynchronization; see resync.
func (c *Config) resyncOnce() ([]string, error) {
	m, err := c.Dump()
	if err != nil {
		if !etcd.IsNotFound(err) {
			return nil, err
		}
		m = map[string]any{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resyncRetry.pending = false
	return c.mutateLocked(nil, func() {
		c.emptyCacheKeepingFilesLocked()
		for k, v := range m {
			c.storeWatchedLocked(k, v)
		}
	}), nil
}
