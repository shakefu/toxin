package toxin

import (
	"errors"
	"testing"

	"github.com/shakefu/toxin/internal/etcd"
)

// 20-api@Config.Clear::SIDE-EFFECT: without cacheOnly the prefix
// namespace is recursively deleted — and nothing outside it.
func TestClearRecursivelyDeletesThePrefixNamespaceOnly(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/clear-ns/app.key", "1")
	rawPut(t, raw, "/clear-ns/sub/nested", "2")
	rawPut(t, raw, "/clear-other/survivor", "3")

	c := newTestConfig(t, WithPrefix("clear-ns/"), WithAllowClear(true))
	if err := c.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}

	entries, err := raw.Read(t.Context(), "/clear-ns", true)
	if err != nil && !etcd.IsNotFound(err) {
		t.Fatalf("raw read after Clear: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("keys survived under the cleared namespace: %v", entries)
	}
	if _, ok := rawGet(t, raw, "/clear-other/survivor"); !ok {
		t.Error("Clear deleted a key outside the namespace prefix")
	}
}

// 20-api@Config.Clear::SIDE-EFFECT: a namespace that is already empty
// succeeds without error and leaves the cache as it is.
func TestClearEmptyNamespaceSucceedsAndLeavesCache(t *testing.T) {
	c := newTestConfig(t, WithPrefix("clear-empty/"), WithAllowClear(true))

	if _, err := c.Get("cached.default", "kept"); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := c.Clear(); err != nil {
		t.Fatalf("Clear of an empty namespace errored: %v", err)
	}
	got, err := c.Get("cached.default", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "kept" {
		t.Errorf("cache after clearing an empty namespace = %v, want it left as it was", got)
	}
}

// 20-api@Config.Clear::SIDE-EFFECT: when the namespace delete removed
// entries, the cache is emptied.
func TestClearEmptiesCacheWhenEntriesWereDeleted(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/clear-cache/app.key", `"stored"`)

	c := newTestConfig(t, WithPrefix("clear-cache/"), WithAllowClear(true))
	if _, err := c.Get("app.key", nil); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if err := c.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Errorf("cache after Clear = %v, want it emptied", got)
	}
}

// 20-api@Config.Clear::SIDE-EFFECT: with cacheOnly the cache alone is
// emptied and etcd is untouched.
func TestClearCacheOnlyEmptiesCacheWithoutEtcd(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/clear-only/app.key", `"stored"`)

	c := newTestConfig(t, WithPrefix("clear-only/"), WithAllowClear(true))
	if _, err := c.Get("app.key", nil); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if err := c.Clear(CacheOnly(true)); err != nil {
		t.Fatalf("Clear(cacheOnly): %v", err)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Errorf("cache after Clear(cacheOnly) = %v, want it emptied", got)
	}
	if _, ok := rawGet(t, raw, "/clear-only/app.key"); !ok {
		t.Error("Clear(cacheOnly) deleted from etcd, want the cache only")
	}
}

// 20-api@Config.Clear::SIDE-EFFECT: cacheOnly empties the cache without requiring allowClear or contacting etcd.
// 20-api@Config.Clear::SIDE-EFFECT: with allowClear off, cacheOnly unset and
// etcd configured, Clear leaves the cache and the prefix namespace untouched.
func TestClearCacheOnlyWithoutAllowClearPreservesEtcd(t *testing.T) {
	raw := newRawClient(t)
	c := newTestConfig(t, WithPrefix("clear-cacheonly-noallow/"), WithAllowClear(false))
	if err := c.Set("app.key", "stored"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := c.Clear(CacheOnly(true)); err != nil {
		t.Fatalf("Clear(cacheOnly): %v", err)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil || got != nil {
		t.Errorf("cache after Clear(cacheOnly) = %v, want empty (err %v)", got, err)
	}
	if v, ok := rawGet(t, raw, "/clear-cacheonly-noallow/app.key"); !ok || v != "stored" {
		t.Errorf("raw etcd after Clear(cacheOnly) = %q, %v; want stored", v, ok)
	}
	// Reading through etcd repopulates the cache for the guarded-Clear check.
	if got, err := c.Get("app.key", nil, Cached(false)); err != nil || got != "stored" {
		t.Errorf("etcd value after Clear(cacheOnly) = %v, %v; want stored", got, err)
	}
	if err := c.Clear(); err == nil || err.Error() != "clear() is not allowed on this instance" {
		t.Errorf("Clear() error = %v, want allowClear guard", err)
	}
	if got, err := c.Get("app.key", nil, CacheOnly(true)); err != nil || got != "stored" {
		t.Errorf("cache after guarded Clear() = %v, %v; want stored", got, err)
	}
	if got, err := c.Get("app.key", nil, Cached(false), CacheResult(false)); err != nil || got != "stored" {
		t.Errorf("etcd value after guarded Clear() = %v, %v; want stored", got, err)
	}
	if v, ok := rawGet(t, raw, "/clear-cacheonly-noallow/app.key"); !ok || v != "stored" {
		t.Errorf("raw etcd after guarded Clear() = %q, %v; want stored", v, ok)
	}
}

// 20-api@Config.Clear::SIDE-EFFECT: cacheOnly empties the cache without
// requiring allowClear or contacting etcd.
func TestClearCacheOnlyDoesNotContactEtcd(t *testing.T) {
	c := newTestConfig(t, WithPrefix("clear-cacheonly-closed/"), WithAllowClear(false))
	if err := c.Set("app.key", "stored"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := c.client.Close(); err != nil {
		t.Fatalf("closing the client: %v", err)
	}

	if err := c.Clear(CacheOnly(true)); err != nil {
		t.Fatalf("Clear(cacheOnly) with closed etcd client: %v", err)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil || got != nil {
		t.Errorf("cache after Clear(cacheOnly) = %v, %v; want empty cache", got, err)
	}
}

// root@toxin::INVARIANT: etcd failures surface to library callers as
// errors — an etcd delete failure other than not-found is returned by
// Clear, not treated as the already-empty namespace.
func TestClearSurfacesEtcdDeleteFailure(t *testing.T) {
	c := newTestConfig(t, WithPrefix("clear-fail/"), WithAllowClear(true))
	if err := c.Set("app.key", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := c.client.Close(); err != nil {
		t.Fatalf("closing the client: %v", err)
	}

	err := c.Clear()
	if err == nil {
		t.Fatal("Clear succeeded against a closed cluster, want the etcd failure")
	}
	var etcdErr *etcd.Error
	if !errors.As(err, &etcdErr) {
		t.Errorf("error %q is not shaped as an etcd failure", err)
	}
}
