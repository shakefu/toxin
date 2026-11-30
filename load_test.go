package toxin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shakefu/toxin/internal/etcd"
	"github.com/shakefu/toxin/internal/testutil"
)

// 20-api@Config.Load::INPUT: a nested map flattens into dot-notation keys
// by recursing through nested maps only; a slice stays a single value, a
// top-level key that already contains a dot is kept as-is, and a nested
// empty map is stored as an empty map value.
func TestLoadFlattensNestedMapIntoDotNotationKeys(t *testing.T) {
	c := newTestConfig(t, WithPrefix("load-flat/"))

	nested := map[string]any{
		"app": map[string]any{
			"db":    map[string]any{"host": "db.example.com", "port": 5432},
			"flag":  true,
			"hosts": []any{"a", "b"},
			"empty": map[string]any{},
		},
		"already.dotted": map[string]any{"kept": "whole"},
		"top":            "level",
	}
	cache, err := c.Load(WithConfig(nested))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := map[string]any{
		"app.db.host":    "db.example.com",
		"app.db.port":    5432,
		"app.flag":       true,
		"app.hosts":      []any{"a", "b"},
		"app.empty":      map[string]any{},
		"already.dotted": map[string]any{"kept": "whole"},
		"top":            "level",
	}
	for key, wantVal := range want {
		got, ok := cache[key]
		if !ok {
			t.Fatalf("cache lacks flattened key %q: %v", key, cache)
			continue
		}
		if !jsonEqual(t, got, wantVal) {
			t.Errorf("cache[%q] = %#v, want %#v", key, got, wantVal)
		}
	}
	if len(cache) != len(want) {
		t.Errorf("cache has %d keys, want %d: %v", len(cache), len(want), cache)
	}
}

// 20-api@Config.Load::RETURN: with no config given and the namespace
// holding nothing, Load yields an empty cache without error.
func TestLoadEmptyNamespaceYieldsEmptyCacheWithoutError(t *testing.T) {
	c := newTestConfig(t, WithPrefix("load-empty/"))

	cache, err := c.Load()
	if err != nil {
		t.Fatalf("Load of an empty namespace errored: %v", err)
	}
	if len(cache) != 0 {
		t.Errorf("Load of an empty namespace = %v, want an empty cache", cache)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: with no config given and no cache file
// read, the etcd configuration under the prefix is loaded into the cache;
// the default cacheOnly leaves etcd untouched.
func TestLoadWithoutConfigLoadsEtcdIntoCache(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/load-etcd/app.key", `"stored"`)

	c := newTestConfig(t, WithPrefix("load-etcd/"))
	cache, err := c.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cache["app.key"] != "stored" {
		t.Errorf("cache[app.key] = %v, want %q", cache["app.key"], "stored")
	}

	// The cached value answers without contacting etcd after the raw
	// delete.
	if _, _, err := raw.Delete(t.Context(), "/load-etcd/app.key", false); err != nil {
		t.Fatalf("raw delete: %v", err)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "stored" {
		t.Errorf("cacheOnly Get after Load = %v, want the loaded %q", got, "stored")
	}
}

// 20-api@Config.Load::SIDE-EFFECT: with no config given and a file cache
// configured, the file cache is read in place of etcd, populating the
// cache without contacting etcd, clearing it or saving the file.
func TestLoadReadsFileCacheInPlaceOfEtcd(t *testing.T) {
	dir := t.TempDir()
	clearToxinEnv(t)
	t.Setenv("TOXIN_ETCD", testutil.Etcd(t))
	t.Setenv("TOXIN_CACHE", dir)

	seed := NewFileCache("load-fc/", dir)
	if err := seed.Save(map[string]any{"file.key": "from-file"}); err != nil {
		t.Fatalf("seeding the cache file: %v", err)
	}

	c, err := New(WithPrefix("load-fc/"))
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}
	cache, err := c.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cache["file.key"] != "from-file" {
		t.Fatalf("cache[file.key] = %v, want %q from the cache file", cache["file.key"], "from-file")
	}

	// The value answers without contacting etcd.
	got, err := c.Get("file.key", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "from-file" {
		t.Errorf("cacheOnly Get after file-cache Load = %v, want %q", got, "from-file")
	}

	// The cache file was not rewritten by the load.
	data, err := os.ReadFile(seed.Filename())
	if err != nil {
		t.Fatalf("reading the cache file: %v", err)
	}
	var onDisk map[string]any
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatalf("cache file is not JSON: %v", err)
	}
	if len(onDisk) != 1 || onDisk["file.key"] != "from-file" {
		t.Errorf("cache file changed by a file-cache load: %v", onDisk)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: fileCacheOnly never contacts etcd.
func TestLoadFileCacheOnlyNeverContactsEtcd(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/load-fconly/app.key", `"stored"`)

	dir := t.TempDir()
	clearToxinEnv(t)
	t.Setenv("TOXIN_ETCD", testutil.Etcd(t))
	t.Setenv("TOXIN_CACHE", dir)
	c, err := New(WithPrefix("load-fconly/"))
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}

	cache, err := c.Load(FileCacheOnly(true))
	if err != nil {
		t.Fatalf("Load(fileCacheOnly): %v", err)
	}
	if len(cache) != 0 {
		t.Errorf("Load(fileCacheOnly) = %v, want the untouched cache", cache)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Errorf("cacheOnly Get after fileCacheOnly Load = %v, want no etcd data", got)
	}
	if _, ok := rawGet(t, raw, "/load-fconly/app.key"); !ok {
		t.Error("the etcd namespace changed under a fileCacheOnly load")
	}
}

// 20-api@Config.Load::SIDE-EFFECT: with merge false the cache is cleared
// before loading; with merge true (the default) loaded keys merge over
// the cache.
func TestLoadMergeFalseClearsCacheFirst(t *testing.T) {
	c := newTestConfig(t, WithPrefix("load-merge/"))

	if _, err := c.Get("old.default", "stale"); err != nil {
		t.Fatalf("Get: %v", err)
	}
	cache, err := c.Load(WithConfig(map[string]any{"new": "key"}), Merge(false))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := cache["old.default"]; ok {
		t.Errorf("merge=false kept the old cache entry: %v", cache)
	}
	if cache["new"] != "key" {
		t.Errorf("cache[new] = %v, want %q", cache["new"], "key")
	}
}

// 20-api@Config.Load::SIDE-EFFECT: with cacheOnly false every loaded key
// is written to etcd, merged over what exists rather than replacing it.
func TestLoadCacheOnlyFalseWritesThroughToEtcdMerged(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/load-write/kept.key", `"kept"`)

	c := newTestConfig(t, WithPrefix("load-write/"))
	_, err := c.Load(
		WithConfig(map[string]any{"added.key": "added"}),
		CacheOnly(false),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got, ok := rawGet(t, raw, "/load-write/added.key"); !ok || got != "added" {
		t.Errorf("raw /load-write/added.key = %q (%v), want the written %q", got, ok, "added")
	}
	if got, ok := rawGet(t, raw, "/load-write/kept.key"); !ok || got != `"kept"` {
		t.Errorf("raw /load-write/kept.key = %q (%v), want the pre-existing entry left in place", got, ok)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: with no cache file read and a file
// cache configured, the cache file is saved after loading.
func TestLoadSavesCacheFileAfterLoading(t *testing.T) {
	dir := t.TempDir()
	clearToxinEnv(t)
	t.Setenv("TOXIN_ETCD", testutil.Etcd(t))
	t.Setenv("TOXIN_CACHE", dir)
	c, err := New(WithPrefix("load-save/"))
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}
	raw := newRawClient(t)
	rawPut(t, raw, "/load-save/app.key", `"stored"`)

	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	data, err := os.ReadFile(NewFileCache("load-save/", dir).Filename())
	if err != nil {
		t.Fatalf("no cache file saved after loading: %v", err)
	}
	var onDisk map[string]any
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatalf("saved cache file is not JSON: %v", err)
	}
	if onDisk["app.key"] != "stored" {
		t.Errorf("saved cache = %v, want the loaded key", onDisk)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: a supplied config skips the file cache
// read — the file's entries do not leak into the load.
func TestLoadGivenConfigSkipsFileCacheRead(t *testing.T) {
	dir := t.TempDir()
	if err := NewFileCache("load-skip/", dir).Save(map[string]any{"file.key": "from-file"}); err != nil {
		t.Fatalf("seeding the cache file: %v", err)
	}
	clearToxinEnv(t)
	t.Setenv("TOXIN_ETCD", testutil.Etcd(t))
	t.Setenv("TOXIN_CACHE", dir)
	c, err := New(WithPrefix("load-skip/"))
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}

	cache, err := c.Load(WithConfig(map[string]any{"given": "value"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := cache["file.key"]; ok {
		t.Errorf("a supplied config still read the file cache: %v", cache)
	}
	if cache["given"] != "value" {
		t.Errorf("cache[given] = %v, want %q", cache["given"], "value")
	}
}

// 20-api@toxin.ReloadHook::INPUT: hooks register for every subsequent
// load, run bare in registration order, and there is no way to
// unregister one — later loads still run an early hook.
func TestLoadRunsReloadHooksInRegistrationOrder(t *testing.T) {
	c := newTestConfig(t, WithPrefix("load-hooks/"))

	var order []string
	c.AddReloadHook(func() { order = append(order, "first") })
	c.AddReloadHook(func() { order = append(order, "second") })

	if _, err := c.Load(WithConfig(map[string]any{"a": 1})); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Fatalf("hook order after first load = %v, want [first second]", order)
	}

	order = nil
	if _, err := c.Load(WithConfig(map[string]any{"b": 2})); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(order) != 2 {
		t.Errorf("hooks did not stay registered for a later load: %v", order)
	}
}

// 20-api@toxin.Reload::SIDE-EFFECT: reload loads the configuration anew;
// with the clear flag set the cached settings are wiped first.
func TestReloadLoadsAnewAndClearWipesFirst(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/reload-ns/app.key", `"fresh"`)

	c := newTestConfig(t, WithPrefix("reload-ns/"))
	if _, err := c.Get("stale.default", "stale"); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if err := c.Reload(true); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	got, err := c.Get("app.key", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "fresh" {
		t.Errorf("cacheOnly Get after Reload = %v, want the reloaded %q", got, "fresh")
	}
	stale, err := c.Get("stale.default", nil, CacheOnly(true))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stale != nil {
		t.Errorf("clear flag left the stale cache entry %v", stale)
	}
}

// root@Sources and 20-api@Config.Load::SIDE-EFFECT: config files override
// the etcd namespace per key, etcd-only keys come from etcd, file-only
// keys from the file, and a default load writes nothing to etcd.
func TestLoadConfigFilesOverrideEtcd(t *testing.T) {
	raw := newRawClient(t)
	// The namespace starts empty even on a repeated run, since the
	// write-through load below leaves keys behind.
	_, _, _ = raw.Delete(t.Context(), "/load-cf-etcd", true)
	rawPut(t, raw, "/load-cf-etcd/shared", `"etcd"`)
	rawPut(t, raw, "/load-cf-etcd/etcd.only", `"etcd"`)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"shared": "file", "file": {"only": "file"}}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-etcd/"), WithConfigFile(path))
	if got := getCached(t, c, "shared"); got != "file" {
		t.Errorf("before Load shared = %v, want the file value", got)
	}
	cache, err := c.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for key, w := range map[string]any{"shared": "file", "etcd.only": "etcd", "file.only": "file"} {
		if cache[key] != w {
			t.Errorf("after Load %s = %v, want %v", key, cache[key], w)
		}
	}
	if got, _ := c.Get("etcd.only", nil); got != "etcd" {
		t.Errorf("Get(etcd.only) = %v, want etcd", got)
	}
	if _, ok := rawGet(t, raw, "/load-cf-etcd/file.only"); ok {
		t.Error("a default Load wrote a config-file key to etcd")
	}
	if got, _ := rawGet(t, raw, "/load-cf-etcd/shared"); got != `"etcd"` {
		t.Errorf("raw shared = %s, want etcd untouched by a default Load", got)
	}

	// An explicit write-through load is the one way file values reach etcd.
	if _, err := c.Load(CacheOnly(false)); err != nil {
		t.Fatalf("Load(cacheOnly false): %v", err)
	}
	if got, _ := rawGet(t, raw, "/load-cf-etcd/file.only"); got != "file" {
		t.Errorf("raw file.only = %q, want it written by Load(CacheOnly(false))", got)
	}
}

// root@Sources and 20-api@Config.Load::SIDE-EFFECT: config files overlay a
// cache file that was read, without rewriting the cache file or the
// config files.
func TestLoadConfigFilesOverlayFileCache(t *testing.T) {
	cacheDir := t.TempDir()
	seed := NewFileCache("load-cf-fc/", cacheDir)
	if err := seed.Save(map[string]any{"shared": "cache", "cache.only": "cache"}); err != nil {
		t.Fatalf("seeding the cache file: %v", err)
	}
	cacheBefore, err := os.ReadFile(seed.Filename())
	if err != nil {
		t.Fatalf("reading the cache file: %v", err)
	}
	cfgBody := `{"shared": "file", "file": {"only": "file"}}`
	path := writeConfigFile(t, t.TempDir(), "app.json", cfgBody)

	clearConfigEnv(t)
	t.Setenv("TOXIN_ETCD", testutil.Etcd(t))
	t.Setenv("TOXIN_CACHE", cacheDir)
	c, err := New(WithPrefix("load-cf-fc/"), WithConfigFile(path))
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}
	cache, err := c.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for key, w := range map[string]any{"shared": "file", "cache.only": "cache", "file.only": "file"} {
		if cache[key] != w {
			t.Errorf("after Load %s = %v, want %v", key, cache[key], w)
		}
	}
	if after, _ := os.ReadFile(seed.Filename()); string(after) != string(cacheBefore) {
		t.Errorf("cache file rewritten by a file-cache load: %s", after)
	}
	if after, _ := os.ReadFile(path); string(after) != cfgBody {
		t.Errorf("config file modified by a load: %s", after)
	}

	// A malformed config file on a clearing reload keeps every live value.
	writeConfigFile(t, filepath.Dir(path), filepath.Base(path), `{`)
	assertConfigError(t, c.Reload(true), path)
	if got := getCached(t, c, "cache.only"); got != "cache" {
		t.Errorf("after failed Reload(true) cache.only = %v, want cache", got)
	}
	if got := getCached(t, c, "shared"); got != "file" {
		t.Errorf("after failed Reload(true) shared = %v, want file", got)
	}
}

// 20-api@toxin.Reload: a clearing reload against etcd re-reads the config
// files, which still override the reloaded namespace.
func TestReloadClearRereadsConfigFilesOverEtcd(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/reload-cf/shared", `"etcd"`)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"shared": "v1"}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("reload-cf/"), WithConfigFile(path))
	hooks := 0
	c.AddReloadHook(func() { hooks++ })
	writeConfigFile(t, dir, "app.json", `{"shared": "v2"}`)
	if err := c.Reload(true); err != nil {
		t.Fatalf("Reload(true): %v", err)
	}
	if got := getCached(t, c, "shared"); got != "v2" {
		t.Errorf("after Reload(true) shared = %v, want the edited file value", got)
	}

	writeConfigFile(t, dir, "app.json", `[]`)
	assertConfigError(t, c.Reload(true), path)
	if got := getCached(t, c, "shared"); got != "v2" {
		t.Errorf("after failed Reload(true) shared = %v, want v2 kept", got)
	}
	if hooks != 1 {
		t.Errorf("hooks ran %d times, want 1 (none for the failed reload)", hooks)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: a write-through load of a supplied
// config writes the active config-file values too, the supplied config
// winning per key.
func TestLoadSuppliedConfigWriteThroughIncludesConfigFiles(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-given", true)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"shared": "file", "file": {"only": "file"}}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-given/"), WithConfigFile(path))
	_, err := c.Load(
		WithConfig(map[string]any{"shared": "given", "given": map[string]any{"only": "given"}}),
		CacheOnly(false),
	)
	if err != nil {
		t.Fatalf("Load(WithConfig, CacheOnly(false)): %v", err)
	}
	for key, want := range map[string]string{
		"shared": "given", "file.only": "file", "given.only": "given",
	} {
		if got, ok := rawGet(t, raw, "/load-cf-given/"+key); !ok || got != want {
			t.Errorf("raw %s = %q (%v), want %q", key, got, ok, want)
		}
	}
}

// 20-api@Config.Load::SIDE-EFFECT and 10-etcd3@ValueEncoding: config-file
// values written through to etcd keep their JSON types: a json.Number
// stays exact and a map value stays an object.
func TestLoadWriteThroughKeepsConfigFileTypes(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-types", true)
	path := writeConfigFile(t, t.TempDir(), "app.json",
		`{"big": 9007199254740993, "empty": {}, "already.dotted": {"kept": "whole"}}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-types/"), WithConfigFile(path))
	if _, err := c.Load(CacheOnly(false)); err != nil {
		t.Fatalf("Load(CacheOnly(false)): %v", err)
	}

	stored, ok := rawGet(t, raw, "/load-cf-types/big")
	if !ok || stored != "9007199254740993" {
		t.Errorf("raw big = %q (%v), want the exact number", stored, ok)
	}
	if n, ok := etcd.DecodeValue(stored).(json.Number); !ok || n.String() != "9007199254740993" {
		t.Errorf("decoded big = %#v, want json.Number 9007199254740993", etcd.DecodeValue(stored))
	}
	for key, want := range map[string]map[string]any{
		"empty":          {},
		"already.dotted": {"kept": "whole"},
	} {
		stored, ok := rawGet(t, raw, "/load-cf-types/"+key)
		if !ok {
			t.Errorf("raw %s missing", key)
			continue
		}
		decoded, isMap := etcd.DecodeValue(stored).(map[string]any)
		if !isMap || !jsonEqual(t, decoded, want) {
			t.Errorf("decoded %s = %#v from %q, want the object %v", key, etcd.DecodeValue(stored), stored, want)
		}
	}
}

// readCacheFile decodes the file cache's JSON file, failing the test when
// it cannot be read.
func readCacheFile(t *testing.T, fc *FileCache) map[string]any {
	t.Helper()
	data, err := os.ReadFile(fc.Filename())
	if err != nil {
		t.Fatalf("reading the cache file: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decoding the cache file %s: %v", data, err)
	}
	return m
}

// 20-api@Config.Load::SIDE-EFFECT and root@Sources: the cache file saves
// the backing settings alone, so a key removed from a config file is gone
// after a clearing reload instead of resurfacing from the cache file.
func TestLoadCacheFileOmitsConfigFileOnlyKeys(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-backing", true)
	rawPut(t, raw, "/load-cf-backing/etcd.only", `"etcd"`)
	dir, cacheDir := t.TempDir(), t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"json": {"only": "file"}}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-backing/"), WithFileCache(cacheDir), WithConfigFile(path))
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	saved := readCacheFile(t, c.fileCache)
	if _, ok := saved["json.only"]; ok {
		t.Errorf("cache file holds the config-file key: %v", saved)
	}
	if saved["etcd.only"] != "etcd" {
		t.Errorf("cache file etcd.only = %v, want etcd", saved["etcd.only"])
	}

	writeConfigFile(t, dir, "app.json", `{}`)
	if err := c.Reload(true); err != nil {
		t.Fatalf("Reload(true): %v", err)
	}
	if got := getCached(t, c, "json.only"); got != nil {
		t.Errorf("after Reload(true) json.only = %v, want it gone", got)
	}
	if _, ok := readCacheFile(t, c.fileCache)["json.only"]; ok {
		t.Error("cache file holds json.only after its removal from the config file")
	}
}

func TestLoadMergingConfigPreservesShadowedCacheBacking(t *testing.T) {
	clearConfigEnv(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	fc := NewFileCache("backing-merge/", cacheDir)
	if err := fc.Save(map[string]any{"shared": "backing", "keep": "k"}); err != nil {
		t.Fatal(err)
	}
	path := writeConfigFile(t, dir, "app.json", `{"shared":"file","fileonly":"f"}`)
	c, err := New(WithPrefix("backing-merge/"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatal(err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["shared"] != "backing" || saved["keep"] != "k" || saved["z"] != float64(1) {
		t.Fatalf("backing cache = %v", saved)
	}
	if _, ok := saved["fileonly"]; ok {
		t.Fatalf("file-only value persisted: %v", saved)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if err := c.Reload(true); err != nil {
		t.Fatal(err)
	}
	if got := getCached(t, c, "shared"); got != "backing" {
		t.Fatalf("shared = %v", got)
	}
}

func TestSameValueSetPromotesStaleFileValueToBacking(t *testing.T) {
	clearConfigEnv(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"a":"file"}`)
	c, err := New(WithPrefix("same-set/"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err = c.Load(); err != nil {
		t.Fatal(err)
	}
	if err = c.Set("a", "file"); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatal(err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["a"] != "file" || saved["z"] != float64(1) {
		t.Fatalf("cache file = %v", saved)
	}
}

func TestSameValueWithConfigPromotesStaleFileValue(t *testing.T) {
	clearConfigEnv(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"a":"file"}`)
	c, err := New(WithPrefix("same-config/"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err = c.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(WithConfig(map[string]any{"a": "file"})); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatal(err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["a"] != "file" || !jsonEqual(t, saved["z"], 1) {
		t.Fatalf("cache file = %v, want a=file and z=1", saved)
	}
}

// root@Sources: a cache-bypassing Get that falls back to a caller default
// never overwrites a file-shadowed backing entry in the disk cache.
func TestBypassGetDefaultDoesNotClobberShadowedBacking(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-bypass-def", true)
	dir, cacheDir := t.TempDir(), t.TempDir()
	if err := NewFileCache("load-cf-bypass-def/", cacheDir).Save(map[string]any{"shared": "backing"}); err != nil {
		t.Fatal(err)
	}
	path := writeConfigFile(t, dir, "app.json", `{"shared":"file"}`)
	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-bypass-def/"), WithFileCache(cacheDir), WithConfigFile(path))
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, err := c.Get("shared", "fallback", Cached(false)); err != nil || got != "fallback" {
		t.Fatalf("Get(Cached(false)) = %v, %v; want fallback", got, err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatalf("Load(WithConfig): %v", err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["shared"] != "backing" || !jsonEqual(t, saved["z"], 1) {
		t.Fatalf("cache file = %v, want shared=backing and z=1", saved)
	}
}

func TestLoadMergingConfigPreservesShadowedEtcdBacking(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-etcd-backing", true)
	rawPut(t, raw, "/load-cf-etcd-backing/shared", `"etcd"`)
	dir, cacheDir := t.TempDir(), t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"shared":"file","fileonly":"f"}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-etcd-backing/"), WithFileCache(cacheDir), WithConfigFile(path))
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatalf("Load(WithConfig): %v", err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["shared"] != "etcd" || !jsonEqual(t, saved["z"], 1) {
		t.Fatalf("cache file = %v, want shared=etcd and z=1", saved)
	}
	if _, ok := saved["fileonly"]; ok {
		t.Fatalf("file-only value persisted: %v", saved)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if err := c.Reload(true); err != nil {
		t.Fatalf("Reload(true): %v", err)
	}
	if got := getCached(t, c, "shared"); got != "etcd" {
		t.Fatalf("after Reload(true) shared = %v, want etcd", got)
	}
}

func TestClearingLoadsDoNotResurrectRemovedBacking(t *testing.T) {
	clearConfigEnv(t)
	c, err := New(WithPrefix("clear-no-resurrect/"), WithFileCache(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"a": 1})); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"b": 2}), Merge(false)); err != nil {
		t.Fatal(err)
	}
	saved := readCacheFile(t, c.fileCache)
	if len(saved) != 1 || !jsonEqual(t, saved["b"], 2) {
		t.Fatalf("cache file after Merge(false) = %v, want only b=2", saved)
	}

	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/clear-etcd-no-resurrect", true)
	rawPut(t, raw, "/clear-etcd-no-resurrect/a", `"one"`)
	rawPut(t, raw, "/clear-etcd-no-resurrect/b", `"two"`)
	t.Setenv("TOXIN_CONFIG", "")
	ce := newTestConfig(t, WithPrefix("clear-etcd-no-resurrect/"), WithFileCache(t.TempDir()))
	if _, err := ce.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, _, err := raw.Delete(t.Context(), "/clear-etcd-no-resurrect/a", false); err != nil {
		t.Fatalf("raw delete: %v", err)
	}
	if err := os.Remove(ce.fileCache.Filename()); err != nil {
		t.Fatalf("removing cache file: %v", err)
	}
	if err := ce.Reload(true); err != nil {
		t.Fatalf("Reload(true): %v", err)
	}
	saved = readCacheFile(t, ce.fileCache)
	if len(saved) != 1 || saved["b"] != "two" {
		t.Fatalf("cache file after Reload(true) = %v, want only b=two", saved)
	}
}

func TestEtcdSameValueAsDroppedFileKeyPersists(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/etcd-same-dropped", true)
	rawPut(t, raw, "/etcd-same-dropped/a", `"file"`)
	dir, cacheDir := t.TempDir(), t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"a":"file"}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("etcd-same-dropped/"), WithFileCache(cacheDir), WithConfigFile(path))
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatalf("Load(WithConfig): %v", err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["a"] != "file" || !jsonEqual(t, saved["z"], 1) {
		t.Fatalf("cache file = %v, want a=file and z=1", saved)
	}
}

// root@Sources: a config-file key shadowing an etcd value, once removed
// from the file, gives way to the etcd value again on a clearing reload.
func TestReloadRestoresEtcdValueShadowedByRemovedFileKey(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-shadow", true)
	rawPut(t, raw, "/load-cf-shadow/shared", `"etcd"`)
	dir, cacheDir := t.TempDir(), t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"shared": "file"}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-shadow/"), WithFileCache(cacheDir), WithConfigFile(path))
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := getCached(t, c, "shared"); got != "file" {
		t.Fatalf("shared = %v, want the file value", got)
	}
	if got := readCacheFile(t, c.fileCache)["shared"]; got != "etcd" {
		t.Errorf("cache file shared = %v, want the backing etcd value", got)
	}

	writeConfigFile(t, dir, "app.json", `{}`)
	if err := c.Reload(true); err != nil {
		t.Fatalf("Reload(true): %v", err)
	}
	if got := getCached(t, c, "shared"); got != "etcd" {
		t.Errorf("after Reload(true) shared = %v, want the etcd value back", got)
	}
}

// root@Sources: without etcd, a config file's secret never reaches the
// cache file, which holds the empty backing settings.
func TestLoadNoEtcdCacheFileHoldsNoConfigFileSecret(t *testing.T) {
	clearConfigEnv(t)
	cacheDir := t.TempDir()
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"db": {"password": "s3cr3t"}}`)
	c, err := New(WithPrefix("load-cf-secret/"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := getCached(t, c, "db.password"); got != "s3cr3t" {
		t.Errorf("db.password = %v, want the file value served", got)
	}
	data, err := os.ReadFile(c.fileCache.Filename())
	if err != nil {
		t.Fatalf("reading the cache file: %v", err)
	}
	if string(data) != "{}" {
		t.Errorf("cache file = %s, want {}", data)
	}
}

// parentPrefix reads the resolved parent's prefix, "" while unresolved.
func parentPrefix(c *Config) string {
	c.resolveMu.Lock()
	defer c.resolveMu.Unlock()
	if c.parent == nil {
		return ""
	}
	return c.parent.prefix
}

// 20-api@Inheritance and root@Sources: the first parent resolution of a
// load uses the inherit key the re-read config files hold, not the value
// cached at construction; a failed read leaves the parent unresolved, and
// a resolved parent stays fixed for the config's life.
func TestLoadFirstInheritResolutionUsesStagedConfigFiles(t *testing.T) {
	raw := newRawClient(t)
	for _, ns := range []string{"/load-inh-child", "/load-inh-a", "/load-inh-b"} {
		_, _, _ = raw.Delete(t.Context(), ns, true)
	}
	rawPut(t, raw, "/load-inh-a/key", `"a"`)
	rawPut(t, raw, "/load-inh-b/key", `"b"`)
	rawPut(t, raw, "/load-inh-child/own", `"own"`)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"config": {"inherit": "load-inh-a/"}}`)

	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-inh-child/"), WithConfigFile(path))

	// A failed read before the first load resolves nothing.
	writeConfigFile(t, dir, "app.json", `{`)
	assertConfigError(t, c.Reload(false), path)
	if got := parentPrefix(c); got != "" {
		t.Errorf("after a failed read parent = %q, want unresolved", got)
	}

	writeConfigFile(t, dir, "app.json", `{"config": {"inherit": "load-inh-b/"}}`)
	cache, err := c.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := parentPrefix(c); got != "load-inh-b/" {
		t.Errorf("parent = %q, want load-inh-b/ from the re-read file", got)
	}
	if cache["key"] != "b" {
		t.Errorf("inherited key = %v, want b", cache["key"])
	}

	writeConfigFile(t, dir, "app.json", `{"config": {"inherit": "load-inh-a/"}}`)
	if err := c.Reload(true); err != nil {
		t.Fatalf("Reload(true): %v", err)
	}
	if got := parentPrefix(c); got != "load-inh-b/" {
		t.Errorf("after Reload parent = %q, want it fixed at load-inh-b/", got)
	}
}

// 20-api@Inheritance: a parent staged from the re-read config files is
// withdrawn when the load's source read then fails, and a later successful
// load resolves it from the staged file value.
func TestLoadFailedReadWithdrawsStagedParent(t *testing.T) {
	clearConfigEnv(t)
	cacheDir := t.TempDir()
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"config": {"inherit": "stale-parent/"}}`)
	c, err := New(WithPrefix("load-unstage/"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	writeConfigFile(t, dir, "app.json", `{"config": {"inherit": "fresh-parent/"}}`)
	if err := os.WriteFile(c.fileCache.Filename(), []byte(`{`), 0o600); err != nil {
		t.Fatalf("corrupting the cache file: %v", err)
	}
	if err := c.Reload(false); err == nil {
		t.Fatal("Reload over a corrupt cache file succeeded")
	}
	if got := parentPrefix(c); got != "" {
		t.Errorf("after a failed load parent = %q, want unresolved", got)
	}

	if err := os.Remove(c.fileCache.Filename()); err != nil {
		t.Fatalf("removing the cache file: %v", err)
	}
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := parentPrefix(c); got != "fresh-parent/" {
		t.Errorf("parent = %q, want fresh-parent/ from the staged file", got)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: an explicit Set that replaced a
// config-file value is backing data and survives into the cache file.
func TestLoadCacheFileKeepsSetOverConfigFileKey(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"a": "file"}`)
	c, err := New(WithPrefix("load-cf-set/"), WithFileCache(t.TempDir()), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Set("a", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatalf("Load(WithConfig): %v", err)
	}
	saved := readCacheFile(t, c.fileCache)
	if saved["a"] != "set" || !jsonEqual(t, saved["z"], 1) {
		t.Errorf("cache file = %v, want a=set and z=1", saved)
	}
}

// root@Sources: a credential dropped from a config file stays live after a
// merging load but never reaches the cache file on a later save.
func TestLoadDroppedConfigFileSecretNeverSaved(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"db": {"password": "s3cr3t"}}`)
	c, err := New(WithPrefix("load-cf-dropped/"), WithFileCache(t.TempDir()), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Set("keep", "me"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := getCached(t, c, "db.password"); got != "s3cr3t" {
		t.Errorf("after a merging Load db.password = %v, want it still live", got)
	}
	if err := os.Remove(c.fileCache.Filename()); err != nil {
		t.Fatalf("removing the cache file: %v", err)
	}
	if _, err := c.Load(); err != nil {
		t.Fatalf("second Load: %v", err)
	}
	data, err := os.ReadFile(c.fileCache.Filename())
	if err != nil {
		t.Fatalf("reading the cache file: %v", err)
	}
	if strings.Contains(string(data), "s3cr3t") {
		t.Errorf("cache file holds the dropped secret: %s", data)
	}
	if !strings.Contains(string(data), `"keep":"me"`) {
		t.Errorf("cache file = %s, want the backing keep=me saved", data)
	}
}

// rawDecoded reads and decodes a raw etcd value, nil when absent.
func rawDecoded(t *testing.T, raw *etcd.Client, key string) any {
	t.Helper()
	got, ok := rawGet(t, raw, key)
	if !ok {
		return nil
	}
	return etcd.DecodeValue(got)
}

// 20-api@Config.Load::SIDE-EFFECT and root@Sources: a merging write-through
// load of a supplied config never reverts an explicit Set on a config-file
// key the supplied config omits, in etcd or in memory.
func TestLoadWriteThroughKeepsExplicitSetOnFileKey(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-explicit", true)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"a": "file", "b": "file"}`)
	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-explicit/"), WithConfigFile(path))

	if err := c.Set("a", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1}), CacheOnly(false)); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := rawDecoded(t, raw, "/load-cf-explicit/a"); got != "set" {
		t.Errorf("etcd a = %v, want the explicit set kept", got)
	}
	if got := getCached(t, c, "a"); got != "set" {
		t.Errorf("cached a = %v, want the explicit set kept", got)
	}
	if got := rawDecoded(t, raw, "/load-cf-explicit/b"); got != "file" {
		t.Errorf("etcd b = %v, want the file value written through", got)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: a supplied config that sets an
// explicitly overridden key wins, and stays explicit for later loads.
func TestLoadSuppliedConfigReplacesExplicitSet(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-replace", true)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"a": "file"}`)
	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-replace/"), WithConfigFile(path))

	if err := c.Set("a", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"a": "given"}), CacheOnly(false)); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 2}), CacheOnly(false)); err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if got := rawDecoded(t, raw, "/load-cf-replace/a"); got != "given" {
		t.Errorf("etcd a = %v, want the supplied value", got)
	}
	if got := getCached(t, c, "a"); got != "given" {
		t.Errorf("cached a = %v, want the supplied value", got)
	}
}

// root@Sources: a Set of the very value a config file holds is still an
// explicit override: it survives a load and is saved to the cache file.
func TestLoadSameValueSetIsExplicit(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"a": "file"}`)
	c, err := New(WithPrefix("load-cf-same/"), WithFileCache(t.TempDir()), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Set("a", "file"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1})); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := getCached(t, c, "a"); got != "file" {
		t.Errorf("cached a = %v, want file", got)
	}
	if saved := readCacheFile(t, c.fileCache); saved["a"] != "file" {
		t.Errorf("cache file = %v, want the explicit a saved", saved)
	}
}

// root@Sources: a cache-bypassing read that caches the etcd value over a
// config-file value is not an explicit override; a write-through load
// still writes the file value.
func TestLoadBypassGetIsNotExplicit(t *testing.T) {
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/load-cf-bypass", true)
	rawPut(t, raw, "/load-cf-bypass/a", `"etcd"`)
	path := writeConfigFile(t, t.TempDir(), "app.json", `{"a": "file"}`)
	t.Setenv("TOXIN_CONFIG", "")
	c := newTestConfig(t, WithPrefix("load-cf-bypass/"), WithConfigFile(path))

	if got, err := c.Get("a", nil, Cached(false)); err != nil || got != "etcd" {
		t.Fatalf("bypass Get = %v, %v; want etcd", got, err)
	}
	c.mu.Lock()
	_, explicit := c.explicitKeys["a"]
	c.mu.Unlock()
	if explicit {
		t.Error("a bypass Get marked a as explicit")
	}
	if _, err := c.Load(WithConfig(map[string]any{"z": 1}), CacheOnly(false)); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := rawDecoded(t, raw, "/load-cf-bypass/a"); got != "file" {
		t.Errorf("etcd a = %v, want the file value written through", got)
	}
}

// 20-api@Inheritance and root@Sources: a file that drops or retypes the
// inherit key before the first inherited lookup never lets the stale
// cached file value resolve the parent; the namespace decides instead. A
// file that cannot be read fails the load and keeps the live value.
func TestLoadDroppedInheritKeyIgnoresStaleFileValue(t *testing.T) {
	raw := newRawClient(t)
	for _, ns := range []string{"/load-inh-drop", "/load-inh-drop-ns", "/load-inh-drop-a"} {
		_, _, _ = raw.Delete(t.Context(), ns, true)
	}
	rawPut(t, raw, "/load-inh-drop-a/key", `"a"`)
	t.Setenv("TOXIN_CONFIG", "")
	stale := `{"config": {"inherit": "load-inh-drop-a/"}}`

	for name, tc := range map[string]struct {
		body, nsInherit, want string
	}{
		"dropped with empty namespace": {`{}`, "", ""},
		"dropped with namespace value": {`{}`, `"load-inh-drop-ns/"`, "load-inh-drop-ns/"},
		"retyped to a number":          {`{"config": {"inherit": 5}}`, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _ = raw.Delete(t.Context(), "/load-inh-drop", true)
			rawPut(t, raw, "/load-inh-drop/own", `"own"`)
			if tc.nsInherit != "" {
				rawPut(t, raw, "/load-inh-drop/config.inherit", tc.nsInherit)
			}
			dir := t.TempDir()
			path := writeConfigFile(t, dir, "app.json", stale)
			c := newTestConfig(t, WithPrefix("load-inh-drop/"), WithConfigFile(path))
			writeConfigFile(t, dir, "app.json", tc.body)
			cache, err := c.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := parentPrefix(c); got != tc.want {
				t.Errorf("parent = %q, want %q", got, tc.want)
			}
			if cache["key"] == "a" {
				t.Error("inherited from the stale file parent")
			}
			if tc.want == "" && c.inheritanceEnabled() {
				t.Error("inheritance still enabled, want it disabled by rule 4")
			}
		})
	}

	t.Run("corrupt file keeps the live value", func(t *testing.T) {
		_, _, _ = raw.Delete(t.Context(), "/load-inh-drop", true)
		rawPut(t, raw, "/load-inh-drop/own", `"own"`)
		dir := t.TempDir()
		path := writeConfigFile(t, dir, "app.json", stale)
		c := newTestConfig(t, WithPrefix("load-inh-drop/"), WithConfigFile(path))
		writeConfigFile(t, dir, "app.json", `{`)
		assertConfigError(t, c.Reload(false), path)
		if got := parentPrefix(c); got != "" {
			t.Errorf("after a failed load parent = %q, want unresolved", got)
		}
		if got, _ := c.Get("key", nil); got != "a" {
			t.Errorf("Get(key) = %v, want a via the still-live inherit value", got)
		}
	})
}

// root@Sources: Load(FileCacheOnly(true)) never contacts etcd, also when
// the files dropped the inherit key: the cache file's inherit key decides.
func TestLoadFileCacheOnlyDroppedInheritStaysOffline(t *testing.T) {
	clearConfigEnv(t)
	cacheDir, dir := t.TempDir(), t.TempDir()
	seed := NewFileCache("load-fco-inh/", cacheDir)
	if err := seed.Save(map[string]any{"config.inherit": "cache-parent/", "x": "cache"}); err != nil {
		t.Fatalf("seeding the cache file: %v", err)
	}
	path := writeConfigFile(t, dir, "app.json", `{"config": {"inherit": "file-parent/"}}`)
	// Nothing listens here: any etcd contact would fail or hang.
	c, err := New(WithPrefix("load-fco-inh/"), WithHosts("127.0.0.1:1"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)

	done := make(chan error, 1)
	go func() { _, err := c.Load(FileCacheOnly(true)); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Load(FileCacheOnly): %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Load(FileCacheOnly) blocked, so it contacted etcd")
	}
	if got := parentPrefix(c); got != "cache-parent/" {
		t.Errorf("parent = %q, want cache-parent/ from the cache file", got)
	}
	if got := getCached(t, c, "x"); got != "cache" {
		t.Errorf("x = %v, want cache", got)
	}
}

func TestLoadDiskCacheDroppedInheritStaysOffline(t *testing.T) {
	clearConfigEnv(t)
	cacheDir, dir := t.TempDir(), t.TempDir()
	if err := NewFileCache("disk-drop-inh/", cacheDir).Save(map[string]any{"config.inherit": "disk-parent/"}); err != nil {
		t.Fatal(err)
	}
	path := writeConfigFile(t, dir, "app.json", `{"config":{"inherit":"old-parent/"}}`)
	c, err := New(WithPrefix("disk-drop-inh/"), WithHosts("127.0.0.1:1"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	done := make(chan error, 1)
	go func() { _, e := c.Load(); done <- e }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Load contacted unreachable etcd")
	}
	if got := parentPrefix(c); got != "disk-parent/" {
		t.Fatalf("parent = %q", got)
	}
}

func TestLoadNoEtcdDiskCacheDroppedInheritResolvesParent(t *testing.T) {
	clearConfigEnv(t)
	cacheDir, dir := t.TempDir(), t.TempDir()
	for prefix, values := range map[string]map[string]any{"noetcd-child/": {"config.inherit": "noetcd-parent/"}, "noetcd-parent/": {"inherited": "yes"}} {
		if err := NewFileCache(prefix, cacheDir).Save(values); err != nil {
			t.Fatal(err)
		}
	}
	path := writeConfigFile(t, dir, "app.json", `{"config":{"inherit":"old-parent/"}}`)
	c, err := New(WithPrefix("noetcd-child/"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err := c.Load(); err != nil {
		t.Fatal(err)
	}
	if got := parentPrefix(c); got != "noetcd-parent/" {
		t.Fatalf("parent = %q", got)
	}
	if got, err := c.Get("inherited", nil); err != nil || got != "yes" {
		t.Fatalf("Get = %v, %v", got, err)
	}
}

func TestLoadDiskCacheWithoutInheritDisablesOffline(t *testing.T) {
	clearConfigEnv(t)
	cacheDir, dir := t.TempDir(), t.TempDir()
	if err := NewFileCache("disk-no-inh/", cacheDir).Save(map[string]any{"x": "cache"}); err != nil {
		t.Fatal(err)
	}
	path := writeConfigFile(t, dir, "app.json", `{"config":{"inherit":"old-parent/"}}`)
	c, err := New(WithPrefix("disk-no-inh/"), WithHosts("127.0.0.1:1"), WithFileCache(cacheDir), WithConfigFile(path))
	if err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	done := make(chan error, 1)
	go func() { _, e := c.Load(); done <- e }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Load contacted unreachable etcd")
	}
	if c.inheritanceEnabled() {
		t.Fatal("inheritance remained enabled")
	}
}

func TestLoadResolvedOrDisabledInheritSkipsLookup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		option     Option
		wantParent string
		wantEnable bool
	}{
		{"fixed", WithInheritPrefix("fixed-parent/"), "fixed-parent/", true},
		{"disabled", WithInherit(false), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			dir := t.TempDir()
			path := writeConfigFile(t, dir, "app.json", `{"config":{"inherit":"old-parent/"}}`)
			// No file cache and unreachable etcd: stageInheritParent must
			// return immediately without calling etcdGet.
			c, err := New(WithPrefix("resolved-inh/"), WithHosts("127.0.0.1:1"), WithConfigFile(path), tc.option)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				undo, e := c.stageInheritParent(map[string]any{}, false, nil, false)
				if undo != nil {
					undo()
				}
				done <- e
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("stageInheritParent contacted unreachable etcd")
			}
			if got := parentPrefix(c); got != tc.wantParent {
				t.Fatalf("parent = %q, want %q", got, tc.wantParent)
			}
			if got := c.inheritanceEnabled(); got != tc.wantEnable {
				t.Fatalf("inheritanceEnabled = %v, want %v", got, tc.wantEnable)
			}
		})
	}
}

func TestLoadDiskCacheInheritWinsOverEtcd(t *testing.T) {
	clearConfigEnv(t)
	raw := newRawClient(t)
	_, _, _ = raw.Delete(t.Context(), "/disk-inh-wins", true)
	rawPut(t, raw, "/disk-inh-wins/config.inherit", `"parent-a/"`)
	dir, cacheDir := t.TempDir(), t.TempDir()
	_ = NewFileCache("disk-inh-wins/", cacheDir).Save(map[string]any{"config.inherit": "parent-b/"})
	path := writeConfigFile(t, dir, "app.json", `{"config":{"inherit":"old-parent/"}}`)
	c := newTestConfig(t, WithPrefix("disk-inh-wins/"), WithFileCache(cacheDir), WithConfigFile(path))
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err := c.Load(); err != nil {
		t.Fatal(err)
	}
	if got := parentPrefix(c); got != "parent-b/" {
		t.Fatalf("parent = %q", got)
	}
}

// root@Sources: a Set on a key the file later drops is backing data: a
// re-reading load keeps it live and saves it to the cache file.
func TestLoadSetOnDroppedFileKeyPersists(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "app.json", `{"a": "file"}`)
	c, err := New(WithPrefix("load-cf-setdrop/"), WithFileCache(t.TempDir()), WithConfigFile(path))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Set("a", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	writeConfigFile(t, dir, "app.json", `{}`)
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := getCached(t, c, "a"); got != "set" {
		t.Errorf("a = %v, want the Set value", got)
	}
	if saved := readCacheFile(t, c.fileCache); saved["a"] != "set" {
		t.Errorf("cache file = %v, want a=set persisted", saved)
	}
}
