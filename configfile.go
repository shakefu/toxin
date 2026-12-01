package toxin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// splitConfigFiles splits each entry on commas, trims whitespace and drops
// blank entries, the same list handling as WithHosts and TOXIN_ETCD.
func splitConfigFiles(entries ...string) []string {
	var out []string
	for _, entry := range entries {
		for _, p := range strings.Split(entry, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// readConfigFiles reads and parses every configured config file, in order,
// into one fresh flattened map; a later file's key wins over an earlier
// file's. Nothing in the Config is touched, so a failure leaves the live
// settings as they were. With no files configured it returns nil.
func (c *Config) readConfigFiles() (map[string]any, error) {
	if len(c.configFiles) == 0 {
		return nil, nil
	}
	out := map[string]any{}
	for _, path := range c.configFiles {
		obj, err := readConfigFile(path)
		if err != nil {
			return nil, err
		}
		if len(obj) == 0 {
			// An empty object contributes no keys.
			continue
		}
		flat, err := c.flattenConfigFile(path, obj)
		if err != nil {
			return nil, err
		}
		// Across files the later file wins per key.
		for k, v := range flat {
			out[k] = v
		}
	}
	return out, nil
}

// flattenConfigFile flattens one config file's object into canonical
// (case-coerced) dot-notation keys with the same shape rules as
// flattenConfig, walking keys in sorted order. Two entries in one file that
// name the same canonical key — a dotted key and its nested spelling, or
// keys that differ only by case under case-insensitive mode — fail with
// "Could not read toxin config: <path>: duplicate key "<key>"", so a file
// never resolves a collision by map iteration order.
func (c *Config) flattenConfigFile(path string, obj map[string]any) (map[string]any, error) {
	out := map[string]any{}
	var walk func(cur map[string]any, prop string) error
	put := func(name string, v any) error {
		k := c.coerceKey(name)
		if _, dup := out[k]; dup {
			return fmt.Errorf("Could not read toxin config: %s: duplicate key %q", path, k)
		}
		out[k] = v
		return nil
	}
	walk = func(cur map[string]any, prop string) error {
		if len(cur) == 0 {
			return put(prop, map[string]any{})
		}
		keys := make([]string, 0, len(cur))
		for k := range cur {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := cur[k]
			if prop == "" && hasInnerDot(k) {
				if err := put(k, v); err != nil {
					return err
				}
				continue
			}
			name := k
			if prop != "" {
				name = prop + "." + k
			}
			if child, ok := v.(map[string]any); ok {
				if err := walk(child, name); err != nil {
					return err
				}
				continue
			}
			if err := put(name, v); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(obj, ""); err != nil {
		return nil, err
	}
	// A key that is also a dot-prefix of another key names a leaf and a
	// branch at once, e.g. "a.b" as a map beside a nested "a.b.c".
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for i := 1; i < len(k); i++ {
			if k[i] != '.' {
				continue
			}
			if _, ok := out[k[:i]]; ok {
				return nil, fmt.Errorf("Could not read toxin config: %s: duplicate key %q", path, k[:i])
			}
		}
	}
	return out, nil
}

// configFilesCollide fails when a config file is the file cache toxin
// writes for this prefix in dir: the same cleaned absolute path, the same
// file on disk, or the same path once the parent directories' symlinks are
// resolved. A config file is read-only to toxin, so it must never be the
// file the cache saves over.
func configFilesCollide(dir, prefix string, files []string) error {
	cache := NewFileCache(prefix, dir).Filename()
	cacheAbs, err := filepath.Abs(cache)
	if err != nil {
		cacheAbs = filepath.Clean(cache)
	}
	cacheInfo, cacheStatErr := os.Stat(cacheAbs)
	cacheReal := resolveParent(cacheAbs)
	for _, f := range files {
		abs, err := filepath.Abs(f)
		if err != nil {
			abs = filepath.Clean(f)
		}
		same := abs == cacheAbs
		if !same && cacheStatErr == nil {
			if info, err := os.Stat(abs); err == nil && os.SameFile(info, cacheInfo) {
				same = true
			}
		}
		if !same && cacheReal != "" && resolveParent(abs) == cacheReal {
			same = true
		}
		if same {
			return fmt.Errorf("config file %s is the file cache for this prefix", f)
		}
	}
	return nil
}

// resolveParent resolves the symlinks in an absolute path's parent
// directory and rejoins the base name, or returns "" when the parent
// cannot be resolved.
func resolveParent(abs string) string {
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return ""
	}
	return filepath.Join(parent, filepath.Base(abs))
}

// stageInheritParent resolves a still-unresolved key-based parent from the
// freshly read config-file values, so the first inherited lookup of a load
// never uses an inherit value cached from an earlier read of the files. A
// file that holds the inherit key decides: a string resolves the parent,
// any other value disables inheritance (rule 4). When the files no longer
// hold it but the cached value is still the file-derived one, the inherit
// key is read from the namespace alone — from the cache file instead with
// a cache file that answers the load (or fileCacheOnly), without contacting
// etcd — and a miss disables inheritance. The staged disk cache is passed
// in so parent resolution never performs a second cache-file read.
// Otherwise resolution is left to the usual lazy rule. An already-resolved
// parent stays fixed.
//
// It returns an undo that withdraws the staged state should the load fail
// before installing, or nil when nothing was staged. Already-resolved or
// disabled inheritance returns before any source lookup.
func (c *Config) stageInheritParent(files map[string]any, diskRead bool, diskCached map[string]any, fileCacheOnly bool) (func(), error) {
	c.resolveMu.Lock()
	defer c.resolveMu.Unlock()
	if c.parent != nil || !c.inherit {
		return nil, nil
	}
	key := c.coerceKey(c.inheritKey)
	v, found := files[key]
	if !found {
		c.mu.Lock()
		cur, cached := c.cache[key]
		derived := cached && c.fileDerived(key, cur)
		c.mu.Unlock()
		if !derived {
			return nil, nil
		}
		var err error
		if diskRead {
			v, found = diskCached[key]
		} else if fileCacheOnly {
			v, found = nil, false
		} else {
			v, found, err = c.etcdGet(key)
		}
		if err != nil {
			return nil, err
		}
	}

	if prefix, ok := v.(string); found && ok {
		p := c.makeParent(prefix)
		c.parent = p
		return func() {
			c.resolveMu.Lock()
			defer c.resolveMu.Unlock()
			if c.parent == p {
				c.parent = nil
			}
		}, nil
	}
	c.inherit = false
	return func() {
		c.resolveMu.Lock()
		defer c.resolveMu.Unlock()
		if c.parent == nil && !c.inherit {
			c.inherit = true
		}
	}, nil
}

// fileDerived reports whether a cached value still is the one a config
// file supplied, now or on an earlier read, so it must not be saved to the
// file cache. An explicit override is never file-derived, even when it
// holds the file's value; a different value under the same key, from a
// watch event or a load, is backing data. The caller holds c.mu.
func (c *Config) fileDerived(key string, value any) bool {
	if _, ok := c.explicitKeys[key]; ok {
		return false
	}
	if v, ok := c.fileOverrides[key]; ok && reflect.DeepEqual(v, value) {
		return true
	}
	if v, ok := c.staleFileValues[key]; ok && reflect.DeepEqual(v, value) {
		return true
	}
	return false
}

// pruneStaleFileValues recomputes the stale config-file values after a
// load: earlier stale values and, when the files were re-read, the old
// overrides the new files dropped, each kept only while the cache still
// holds that same value. The caller holds c.mu.
func (c *Config) pruneStaleFileValues(oldOverrides map[string]any, oldExplicit map[string]struct{}, reread bool, loaded map[string]any, fillAbsent bool) {
	stale := map[string]any{}
	keep := func(k string, v any) {
		if !fillAbsent {
			if _, supplied := loaded[k]; supplied {
				return
			}
		}
		if _, supplied := c.fileOverrides[k]; supplied {
			return
		}
		if cur, ok := c.cache[k]; ok && reflect.DeepEqual(cur, v) {
			stale[k] = v
		}
	}
	for k, v := range c.staleFileValues {
		keep(k, v)
	}
	if reread {
		for k, v := range oldOverrides {
			if _, explicit := oldExplicit[k]; !explicit {
				keep(k, v)
			}
		}
	}
	if len(stale) == 0 {
		stale = nil
	}
	c.staleFileValues = stale
}

// dropFileOverrides removes active and stale config-file values from the
// cache and forgets them as overrides, leaving every other cached key,
// explicit overrides included, in place: a Clear that finds the namespace
// already empty still outranks the config files, so etcd events apply to
// their keys again until the next load re-reads the files.
func (c *Config) dropFileOverrides() {
	c.mutate(nil, func() {
		for k := range c.fileOverrides {
			// An explicit override is not a config-file value: it stays.
			if cur, ok := c.cache[k]; ok && c.fileDerived(k, cur) {
				delete(c.cache, k)
				delete(c.defaultKeys, k)
			}
		}
		for k := range c.staleFileValues {
			if cur, ok := c.cache[k]; ok && c.fileDerived(k, cur) {
				delete(c.cache, k)
				delete(c.defaultKeys, k)
			}
		}
		c.fileOverrides = nil
		c.explicitKeys = nil
		c.staleFileValues = nil
	})
}

// readConfigFile reads one JSON config file holding a single top-level
// object, keeping JSON numbers as json.Number. A missing or unreadable file,
// malformed JSON, trailing data, or a top-level value other than an object
// fails with "Could not read toxin config: <cause>", the cause naming the
// path.
func readConfigFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// The *fs.PathError already names the path.
		return nil, fmt.Errorf("Could not read toxin config: %w", err)
	}
	fail := func(err error) error {
		return fmt.Errorf("Could not read toxin config: %s: %w", path, err)
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeJSONValue(dec, "")
	if err != nil {
		if err == io.EOF {
			err = errors.New("empty file, want a JSON object")
		}
		return nil, fail(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return nil, fail(err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fail(fmt.Errorf("top-level JSON value is %s, want an object", jsonKind(v)))
	}
	return obj, nil
}

// decodeJSONValue decodes one JSON value token by token, numbers as
// json.Number, failing on a member name repeated within one object, which
// encoding/json would otherwise resolve silently to the last value. prop is
// the dotted path of the value, for the error.
func decodeJSONValue(dec *json.Decoder, prop string) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := kt.(string)
			if !ok {
				return nil, fmt.Errorf("invalid object key %v", kt)
			}
			name := k
			if prop != "" {
				name = prop + "." + k
			}
			if _, dup := obj[k]; dup {
				return nil, fmt.Errorf("duplicate key %q", name)
			}
			v, err := decodeJSONValue(dec, name)
			if err != nil {
				return nil, unexpectedEOF(err)
			}
			obj[k] = v
		}
		if _, err := dec.Token(); err != nil {
			return nil, unexpectedEOF(err)
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.More() {
			v, err := decodeJSONValue(dec, prop)
			if err != nil {
				return nil, unexpectedEOF(err)
			}
			arr = append(arr, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, unexpectedEOF(err)
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("unexpected %v", delim)
	}
}

// unexpectedEOF turns an end of input inside a value into a syntax error,
// so only an input with no value at all reads as empty.
func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// jsonKind names the kind of a decoded JSON value for an error message.
func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case []any:
		return "an array"
	case string:
		return "a string"
	case json.Number:
		return "a number"
	case bool:
		return "a boolean"
	default:
		return fmt.Sprintf("%T", v)
	}
}

// overlayConfigFiles stores the config-file values over the cache and
// records them as the active config-file overrides that watch events do
// not displace. A nil files map clears the overrides.
func (c *Config) overlayConfigFiles(files map[string]any) {
	c.mutate(nil, func() {
		for k, v := range files {
			c.cache[k] = v
			delete(c.defaultKeys, k)
		}
		c.fileOverrides = files
	})
}

// fileOverridesSnapshot copies the active config-file overrides, an
// explicitly overridden key carrying its cached value instead of the
// file's, so a write-through load never reverts an explicit write.
func (c *Config) fileOverridesSnapshot() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]any, len(c.fileOverrides))
	for k, v := range c.fileOverrides {
		if _, explicit := c.explicitKeys[k]; explicit {
			if cur, ok := c.cache[k]; ok {
				v = cur
			}
		}
		out[k] = v
	}
	return out
}

// storeSet stores a Set value in the cache. With explicit, any stale
// config-file marker is cleared, the value is recorded in backing, and a
// key a config file supplies is recorded as an explicit override. A
// non-explicit write-through updates backing only for keys not supplied by
// a config file.
func (c *Config) storeSet(key string, value any, explicit bool) {
	c.mutate([]string{key}, func() {
		c.cache[key] = value
		delete(c.defaultKeys, key)
		if explicit {
			delete(c.staleFileValues, key)
			if c.isFileOverride(key) {
				c.markExplicit(key)
			}
			c.backing[key] = value
		} else if !c.isFileOverride(key) {
			delete(c.staleFileValues, key)
			c.backing[key] = value
		}
	})
}

// markExplicit records an explicit override of a config-file key. The
// caller holds c.mu.
func (c *Config) markExplicit(key string) {
	if c.explicitKeys == nil {
		c.explicitKeys = map[string]struct{}{}
	}
	c.explicitKeys[key] = struct{}{}
}

// isFileOverride reports whether a config file supplies the key. The caller
// holds c.mu.
func (c *Config) isFileOverride(key string) bool {
	_, ok := c.fileOverrides[key]
	return ok
}
