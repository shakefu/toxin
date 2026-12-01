package toxin

import (
	"reflect"
	"sync"
	"testing"
	"time"
)

// recorder collects OnChange calls.
type recorder struct {
	calls chan []string
}

func newRecorder() *recorder {
	return &recorder{calls: make(chan []string, 64)}
}

func (r *recorder) fn(keys []string) { r.calls <- keys }

// next returns the next call, failing the test at the timeout.
func (r *recorder) next(t *testing.T, what string) []string {
	t.Helper()
	return r.nextWithin(t, 10*time.Second, what)
}

// nextWithin returns the next call, failing the test after d.
func (r *recorder) nextWithin(t *testing.T, d time.Duration, what string) []string {
	t.Helper()
	select {
	case keys := <-r.calls:
		return keys
	case <-time.After(d):
		t.Fatalf("timed out waiting for an OnChange call: %s", what)
		return nil
	}
}

// nextWithout returns the next call that does not consist only of the
// watch probe key, which ensureWatching writes repeatedly.
func (r *recorder) nextWithout(t *testing.T, what string, skip string) []string {
	t.Helper()
	for {
		keys := r.next(t, what)
		var rest []string
		for _, k := range keys {
			if k != skip {
				rest = append(rest, k)
			}
		}
		if len(rest) > 0 {
			return rest
		}
	}
}

// expectKeys fails unless keys equals want.
func expectKeys(t *testing.T, keys []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("OnChange keys = %q, want %q", keys, want)
	}
}

// newLocalConfig constructs a Config without etcd.
func newLocalConfig(t *testing.T, opts ...Option) *Config {
	t.Helper()
	clearToxinEnv(t)
	c, err := New(opts...)
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}
	return c
}

// 20-api@Config.OnChange: Set reports the key; an equal write reports
// nothing, which the next call, holding only a sentinel, proves.
func TestOnChangeSetAndUnchangedValue(t *testing.T) {
	c := newLocalConfig(t)
	r := newRecorder()
	defer c.OnChange(r.fn)()

	if err := c.Set("app.key", "one"); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, r.next(t, "Set"), "app.key")
	if v, ok := c.Lookup("APP.KEY"); !ok || v != "one" {
		t.Errorf("Lookup = %v, %v; want one, true", v, ok)
	}

	if err := c.Set("app.key", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"app": map[string]any{"key": "one"}})); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("sentinel", 1); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, r.next(t, "sentinel Set"), "sentinel")
}

// 20-api@Config.OnChange: one load reports every changed key in one call,
// and Clear reports every removed key.
func TestOnChangeLoadAndClearBatch(t *testing.T) {
	c := newLocalConfig(t)
	if err := c.Set("keep", "same"); err != nil {
		t.Fatal(err)
	}
	r := newRecorder()
	defer c.OnChange(r.fn)()

	if _, err := c.Load(WithConfig(map[string]any{
		"keep": "same",
		"a":    1,
		"b":    map[string]any{"c": 2},
	})); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, r.next(t, "Load"), "a", "b.c")

	if err := c.Clear(); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, r.next(t, "Clear"), "a", "b.c", "keep")
	if _, ok := c.Lookup("keep"); ok {
		t.Error("Lookup found a key after Clear")
	}
}

// 20-api@Config.OnChange: after cancel, the callback is not called again,
// and cancel may be called twice.
func TestOnChangeCancel(t *testing.T) {
	c := newLocalConfig(t)
	gone := newRecorder()
	stays := newRecorder()
	cancel := c.OnChange(gone.fn)
	defer c.OnChange(stays.fn)()

	cancel()
	cancel()
	if err := c.Set("k", 1); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, stays.next(t, "Set"), "k")
	select {
	case keys := <-gone.calls:
		t.Errorf("canceled callback called with %q", keys)
	default:
	}
}

// 20-api@Config.OnChange: a callback may call Lookup and other methods
// without deadlocking, because callbacks never run under the cache lock.
func TestOnChangeCallbackMayCallLookup(t *testing.T) {
	c := newLocalConfig(t)
	got := make(chan any, 1)
	defer c.OnChange(func(keys []string) {
		v, _ := c.Lookup(keys[0])
		_, _ = c.Get("other", "def")
		got <- v
	})()

	done := make(chan struct{})
	go func() {
		_ = c.Set("k", "v")
		close(done)
	}()
	select {
	case v := <-got:
		if v != "v" {
			t.Errorf("Lookup inside callback = %v, want v", v)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("callback calling Lookup deadlocked")
	}
	<-done
}

// 20-api@Config.OnChange: a panicking callback is recovered and logged;
// it and the other callbacks keep receiving later changes.
func TestOnChangePanickingCallback(t *testing.T) {
	c := newLocalConfig(t)
	buf := captureLog(c)
	panics := make(chan struct{}, 4)
	defer c.OnChange(func([]string) {
		panics <- struct{}{}
		panic("boom")
	})()
	r := newRecorder()
	defer c.OnChange(r.fn)()

	for _, k := range []string{"one", "two"} {
		if err := c.Set(k, 1); err != nil {
			t.Fatal(err)
		}
		expectKeys(t, r.next(t, "Set "+k), k)
		<-panics
	}
	if v, ok := c.Lookup("two"); !ok || v != 1 {
		t.Errorf("Lookup after panics = %v, %v", v, ok)
	}
	// The dispatcher logs after recovering; give it a moment to finish.
	waitFor(t, 5*time.Second, "the panic to be logged", func() bool {
		return buf.Len() > 0
	})
}

// 20-api@Config.OnChange: registering and canceling concurrently with
// cache changes is safe (run under -race).
func TestOnChangeConcurrentRegisterCancel(t *testing.T) {
	c := newLocalConfig(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 50 {
				cancel := c.OnChange(func([]string) { _, _ = c.Lookup("k") })
				cancel()
			}
		}()
		go func() {
			defer wg.Done()
			for j := range 50 {
				_ = c.Set("k", i*100+j)
			}
		}()
	}
	wg.Wait()
}

// 20-api@Config.Lookup: a default Get stored is not a value: Lookup
// reports it absent and storing it calls no callback; without etcd a miss
// fetches nothing.
func TestLookupIgnoresGetDefaultWithoutEtcd(t *testing.T) {
	c := newLocalConfig(t)
	r := newRecorder()
	defer c.OnChange(r.fn)()

	if v, _ := c.Get("unset", "def"); v != "def" {
		t.Fatalf("Get = %v, want def", v)
	}
	if v, err := c.Get("unset", nil, CacheOnly(true)); err != nil || v != "def" {
		t.Fatalf("Get cacheOnly = %v, %v; want the stored default", v, err)
	}
	if _, ok := c.Lookup("unset"); ok {
		t.Error("Lookup reported a Get default as a value")
	}
	if err := c.Set("unset", "real"); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, r.next(t, "Set over a default"), "unset")
	if v, ok := c.Lookup("unset"); !ok || v != "real" {
		t.Errorf("Lookup = %v, %v; want real, true", v, ok)
	}
	if c.inflight != nil {
		t.Error("Lookup without etcd scheduled a fetch")
	}
}

// 20-api@Config.Lookup: with caching disabled Lookup reports every key
// absent.
func TestLookupCacheDisabled(t *testing.T) {
	c := newLocalConfig(t, WithCache(false))
	_ = c.Set("k", 1)
	if _, ok := c.Lookup("k"); ok {
		t.Error("Lookup found a key with caching disabled")
	}
}

// 20-api@Config.OnChange: watch puts and deletes report their keys; a
// directory delete reports every removed key in one call.
func TestOnChangeWatchPutDeleteAndDirDelete(t *testing.T) {
	raw := newRawClient(t)
	c := newTestConfig(t, WithPrefix("onchange-watch/"), WithAllowClear(true))
	t.Cleanup(func() { _ = c.Close() })
	c.Watch()
	ensureWatching(t, raw, c, "onchange-watch/")
	r := newRecorder()
	defer c.OnChange(r.fn)()

	rawPut(t, raw, "/onchange-watch/app.num", "42")
	expectKeys(t, r.nextWithout(t, "watch put", "zzprobe"), "app.num")
	if v, ok := c.Lookup("app.num"); !ok || !jsonEqual(t, v, 42) {
		t.Errorf("Lookup after watch put = %v, %v", v, ok)
	}

	// An equal put changes nothing; the sentinel's call proves it.
	rawPut(t, raw, "/onchange-watch/app.num", "42")
	rawPut(t, raw, "/onchange-watch/sentinel", "1")
	expectKeys(t, r.nextWithout(t, "sentinel put", "zzprobe"), "sentinel")

	if _, _, err := raw.Delete(t.Context(), "/onchange-watch/app.num", false); err != nil {
		t.Fatalf("raw delete: %v", err)
	}
	expectKeys(t, r.nextWithout(t, "watch delete", "zzprobe"), "app.num")
	if _, ok := c.Lookup("app.num"); ok {
		t.Error("Lookup found a key the watcher deleted")
	}

	rawPut(t, raw, "/onchange-watch/x", "1")
	expectKeys(t, r.nextWithout(t, "watch put x", "zzprobe"), "x")
	if _, _, err := raw.Delete(t.Context(), "/onchange-watch/", true); err != nil {
		t.Fatalf("raw recursive delete: %v", err)
	}
	expectKeys(t, r.nextWithout(t, "directory delete", "zzprobe"), "sentinel", "x")
}

// 20-api@Config.OnChange: a reload from etcd reports the changed keys in
// one call.
func TestOnChangeReloadFromEtcd(t *testing.T) {
	raw := newRawClient(t)
	c := newTestConfig(t, WithPrefix("onchange-reload/"))
	rawPut(t, raw, "/onchange-reload/a", "1")
	if _, err := c.Load(); err != nil {
		t.Fatal(err)
	}
	r := newRecorder()
	defer c.OnChange(r.fn)()

	rawPut(t, raw, "/onchange-reload/a", "2")
	rawPut(t, raw, "/onchange-reload/b", `"two"`)
	if err := c.Reload(false); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, r.next(t, "Reload"), "a", "b")
	if v, ok := c.Lookup("b"); !ok || v != "two" {
		t.Errorf("Lookup b = %v, %v", v, ok)
	}
}

// 20-api@Config.Lookup: a miss schedules a background fetch whose value
// reaches the cache and the callbacks; a key etcd does not hold is
// remembered as absent; a Get default is not reported.
func TestLookupMissFetchesInBackground(t *testing.T) {
	raw := newRawClient(t)
	c := newTestConfig(t, WithPrefix("onchange-fetch/"), WithInherit(false))
	rawPut(t, raw, "/onchange-fetch/remote", `"there"`)
	r := newRecorder()
	defer c.OnChange(r.fn)()

	if _, ok := c.Lookup("remote"); ok {
		t.Fatal("Lookup reported a key before it was cached")
	}
	expectKeys(t, r.next(t, "background fetch"), "remote")
	if v, ok := c.Lookup("remote"); !ok || v != "there" {
		t.Errorf("Lookup after fetch = %v, %v", v, ok)
	}

	if _, ok := c.Lookup("absent"); ok {
		t.Fatal("Lookup reported an absent key")
	}
	waitFor(t, 10*time.Second, "the absent key to be remembered", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, ok := c.missing["absent"]
		return ok
	})

	if v, _ := c.Get("defaulted", "def"); v != "def" {
		t.Fatalf("Get = %v, want def", v)
	}
	if _, ok := c.Lookup("defaulted"); ok {
		t.Error("Lookup reported a Get default as a value")
	}
	c.mu.Lock()
	_, fetching := c.inflight["defaulted"]
	c.mu.Unlock()
	if fetching {
		t.Error("Lookup fetched a key Get already found unset")
	}
}
