// Package toxin is a configuration library addressed by dot-notation keys
// under a namespace prefix, with optional etcd3 storage. Construct a Config
// with New, then Get, Set, Dump, Load, List, Clear and Watch settings through
// it. Default returns the process-wide instance the package-level shortcuts
// operate on.
package toxin

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/shakefu/toxin/internal/etcd"
	"github.com/shakefu/toxin/internal/log"
)

// Option configures a Config at construction. New accepts any subset of the
// options and supplies defaults for the rest.
type Option func(*options)

// options carries the construction options together with the record of
// which options were supplied, so the TOXIN_* variables that apply only to
// unsupplied options can honor that contract.
type options struct {
	hosts         []string
	prefix        string
	cache         bool
	caseSensitive bool
	inherit       bool
	inheritPrefix string
	inheritKey    string
	inheritDepth  int
	watch         bool
	allowClear    bool
	logLevel      string
	fileCache     string
	configFiles   []string
	env           bool

	prefixSet bool
	watchSet  bool
	depthSet  bool
}

// WithPrefix sets the namespace prefix every setting key is resolved under.
// The prefix is trimmed of whitespace and slashes and given exactly one
// trailing slash; a prefix that trims to nothing is the root "/".
func WithPrefix(prefix string) Option {
	return func(o *options) { o.prefix, o.prefixSet = prefix, true }
}

// WithHosts sets the etcd member list and enables etcd when at least one
// usable member remains: a single comma-separated string, one member per
// argument, or a mix. TOXIN_ETCD, when non-empty and environment reading is
// on, overrides it. With no effective members, the Config uses in-process
// sources instead.
func WithHosts(hosts ...string) Option {
	return func(o *options) { o.hosts = hosts }
}

// WithCache enables (the default) or disables the in-process settings
// cache.
func WithCache(on bool) Option {
	return func(o *options) { o.cache = on }
}

// WithCaseSensitive preserves key case through storage and lookup; without
// it (the default) keys are lowercased.
func WithCaseSensitive(on bool) Option {
	return func(o *options) { o.caseSensitive = on }
}

// WithInherit enables (the default) or disables inheritance. Inheritance
// resolves the parent prefix from the inherit key on first use; a depth of
// zero disables it outright.
func WithInherit(on bool) Option {
	return func(o *options) { o.inherit = on }
}

// WithInheritPrefix fixes the parent prefix at construction, instead of
// resolving it from the inherit key.
func WithInheritPrefix(prefix string) Option {
	return func(o *options) { o.inheritPrefix = prefix }
}

// WithInheritKey sets the key holding the parent prefix (default
// "config.inherit").
func WithInheritKey(key string) Option {
	return func(o *options) { o.inheritKey = key }
}

// WithInheritDepth sets how many levels of inheritance may be consumed
// (default two). TOXIN_INHERIT_DEPTH applies only when this option is not
// supplied.
func WithInheritDepth(depth int) Option {
	return func(o *options) { o.inheritDepth, o.depthSet = depth, true }
}

// WithWatch enables watching the namespace so etcd changes keep the cache
// up to date (the default is off). TOXIN_WATCH applies only when this
// option is not supplied. Watching is skipped with a warning when caching
// is disabled and silently when etcd is not configured.
func WithWatch(on bool) Option {
	return func(o *options) { o.watch, o.watchSet = on, true }
}

// WithAllowClear permits Clear to delete the namespace from etcd when
// etcd is configured and cacheOnly is unset; without it (the default)
// such a Clear refuses. CacheOnly(true) and instances without etcd always
// empty the cache regardless of allowClear.
func WithAllowClear(on bool) Option {
	return func(o *options) { o.allowClear = on }
}

// WithLogLevel sets the log level, one of silly, debug, info, warn or
// critical (the default). TOXIN_LOGLEVEL overrides this option.
func WithLogLevel(level string) Option {
	return func(o *options) { o.logLevel = level }
}

// WithFileCache keeps a JSON file cache of the settings under dir.
// TOXIN_CACHE overrides this option.
func WithFileCache(dir string) Option {
	return func(o *options) { o.fileCache = dir }
}

// WithConfigFile adds JSON config files to the configuration's sources.
// The path is split on commas, each entry trimmed and blank entries
// dropped. Each file must hold a single JSON object; its nested maps
// flatten into dot-notation keys the way Load(WithConfig(...)) does. Files
// apply in the order given, after the inherited chain and the etcd
// namespace or file cache and before explicit in-process writes, and a
// later file wins over an earlier one per key. Repeated config-file options
// append. TOXIN_CONFIG, when environment reading is on, appends its files
// after these.
func WithConfigFile(path string) Option {
	return WithConfigFiles(path)
}

// WithConfigFiles adds several JSON config files to the configuration's
// sources, in order; each entry may itself be comma-separated. See
// WithConfigFile.
func WithConfigFiles(paths ...string) Option {
	return func(o *options) {
		o.configFiles = append(o.configFiles, splitConfigFiles(paths...)...)
	}
}

// WithEnv turns reading of toxin's TOXIN_* runtime environment variables
// on or off; it is on by default. With WithEnv(false), New reads none of
// TOXIN_ETCD, TOXIN_AUTH, TOXIN_SSL_CA, TOXIN_SSL_CERT, TOXIN_SSL_KEY,
// TOXIN_LOGLEVEL, TOXIN_CACHE, TOXIN_CONFIG, TOXIN_PREFIX, TOXIN_WATCH and
// TOXIN_INHERIT_DEPTH, and the Config is built from its options and the
// defaults alone. Per-setting overrides read by toxin.Env are unaffected.
func WithEnv(on bool) Option {
	return func(o *options) { o.env = on }
}

// Config is a configuration bound to one namespace prefix, backed by an
// etcd v3 cluster when hosts are configured and by in-process sources
// otherwise. Its methods are safe for concurrent use.
type Config struct {
	prefix        string // normalized: "config/" or the root "/"
	client        *etcd.Client
	cacheOn       bool
	caseSensitive bool
	allowClear    bool
	inherit       bool
	inheritKey    string
	inheritDepth  int
	log           *log.Logger
	fileCache     *FileCache
	configFiles   []string // the effective config-file order

	// parent is the resolved parent configuration: fixed at construction
	// for constructor-based inheritance, or resolved from the inherit key
	// on the first lookup that needs it. inherit turns false, permanently,
	// when inheritance is disabled by construction, by depth, or by rule 4
	// of the inheritance design.
	parent *Config

	mu      sync.Mutex
	cache   map[string]any
	backing map[string]any
	hooks   []func()
	// fileOverrides holds the config-file keys and values the last read of
	// the config files produced; etcd watch events do not displace them.
	// Guarded by mu, so a watch event's check and store are atomic with
	// respect to a load's overlay.
	fileOverrides map[string]any
	// staleFileValues holds values a config file supplied on an earlier
	// read and no longer supplies, still live in the cache after a merging
	// load. They are never saved to the file cache. Guarded by mu.
	staleFileValues map[string]any
	// explicitKeys holds the config-file keys an explicit Set (or a
	// supplied config) overrode since the files were last read; loads
	// without a re-read keep their values. Guarded by mu.
	explicitKeys map[string]struct{}
	// defaultKeys holds the cached keys whose value is a default Get
	// stored for an unset key; Lookup reports them absent. Any other write
	// of the key removes it. Guarded by mu.
	defaultKeys map[string]struct{}
	// missing holds the keys a background fetch found unset, so Lookup
	// does not read them again; inflight holds the keys being fetched,
	// true once the key changed during the fetch. Guarded by mu.
	missing  map[string]struct{}
	inflight map[string]bool
	fetchSem chan struct{}
	// notifier runs the OnChange callbacks; see notify.go.
	notifier notifier
	// loadRetry and resyncRetry track the background retries of a failed
	// etcd load and a failed watch resynchronization; closed is closed by
	// Close and stops them; bg counts their goroutines. See resync.go.
	// Guarded by mu.
	loadRetry   retryTask
	resyncRetry retryTask
	closed      chan struct{}
	bg          sync.WaitGroup

	// resolveMu serializes inheritance state and lazy resolution of parent.
	resolveMu sync.Mutex

	// localSourceOnce loads a no-etcd parent's file cache at most once.
	localSourceOnce sync.Once
	localSourceErr  error

	watchOnce sync.Once
	watcher   *etcd.Watcher
}

// New constructs a Config bound to the namespace prefix. Etcd is enabled
// only by WithHosts or TOXIN_ETCD; with no effective members the Config uses
// in-process sources and creates no client. TOXIN_ETCD overrides any
// programmatic list when environment reading is on. Other defaults are
// prefix "config/", caching on, case sensitivity off, inheritance on with
// inherit key "config.inherit" and depth two, watching off, clearing off,
// and log level critical.
// TOXIN_LOGLEVEL overrides the log level option, TOXIN_CACHE supplies
// the file cache directory, and TOXIN_CONFIG appends config files after
// those given by WithConfigFile and WithConfigFiles; TOXIN_PREFIX, TOXIN_WATCH and
// TOXIN_INHERIT_DEPTH are consulted only when the corresponding option is
// not supplied. WithEnv(false) turns off every TOXIN_* variable for this
// instance. Watching starts at construction when enabled with etcd, and
// a configured file cache directory is created and opened at construction.
// Every config file is read and parsed at construction, failing with
// "Could not read toxin config: <cause>", and its keys are served at once
// without a Load. The etcd client's diagnostics go through the Config's levelled logger.
func New(opts ...Option) (*Config, error) {
	o := options{
		prefix:       "config/",
		cache:        true,
		inherit:      true,
		inheritKey:   "config.inherit",
		inheritDepth: 2,
		logLevel:     "critical",
		env:          true,
	}
	for _, opt := range opts {
		opt(&o)
	}

	// Every TOXIN_* runtime variable is read here, and only when
	// environment reading is on. An environment variable set to the empty
	// string reads as unset.
	var etcdEnv etcd.Env // the zero Env reads as an empty environment
	envDepth := ""
	if o.env {
		if v := os.Getenv("TOXIN_LOGLEVEL"); v != "" {
			o.logLevel = v
		}
		if v := os.Getenv("TOXIN_CACHE"); v != "" {
			o.fileCache = v
		}
		if !o.depthSet {
			envDepth = os.Getenv("TOXIN_INHERIT_DEPTH")
		}
		if !o.prefixSet {
			if v := os.Getenv("TOXIN_PREFIX"); v != "" {
				o.prefix = v
			}
		}
		if !o.watchSet {
			// Any non-empty TOXIN_WATCH value is truthy.
			if v := os.Getenv("TOXIN_WATCH"); v != "" {
				o.watch = true
			}
		}
		if v := os.Getenv("TOXIN_CONFIG"); v != "" {
			o.configFiles = append(o.configFiles, splitConfigFiles(v)...)
		}
		etcdEnv = etcd.ReadEnv()
	}

	level, err := log.ParseLevel(o.logLevel)
	if err != nil {
		return nil, err
	}

	if envDepth != "" {
		depth, err := strconv.Atoi(envDepth)
		if err != nil || depth < 0 {
			return nil, fmt.Errorf("invalid TOXIN_INHERIT_DEPTH %q", envDepth)
		}
		o.inheritDepth = depth
	}
	if o.inheritDepth < 0 {
		return nil, fmt.Errorf("inheritDepth must be an integer greater than or equal to 0")
	}

	c := &Config{
		prefix:        normalizePrefix(o.prefix, o.caseSensitive),
		cacheOn:       o.cache,
		caseSensitive: o.caseSensitive,
		allowClear:    o.allowClear,
		inheritKey:    o.inheritKey,
		inheritDepth:  o.inheritDepth,
		log:           log.New(os.Stderr, level),
		cache:         map[string]any{},
		backing:       map[string]any{},
		configFiles:   o.configFiles,
	}

	// Config files are read before anything else is opened, so a bad file
	// fails construction fast and without side effects.
	files, err := c.readConfigFiles()
	if err != nil {
		return nil, err
	}
	if c.cacheOn {
		c.overlayConfigFiles(files)
	} else {
		// Recorded but never served: Get reads config-file values only
		// from the cache, which is disabled.
		c.fileOverrides = files
	}

	if o.fileCache != "" {
		// A config file is read-only: it must not be the cache file.
		if err := configFilesCollide(o.fileCache, c.prefix, c.configFiles); err != nil {
			return nil, err
		}
		if err := openFileCacheDir(o.fileCache); err != nil {
			return nil, err
		}
		c.fileCache = NewFileCache(c.prefix, o.fileCache)
	}

	// The etcd client logs its own diagnostics through this Config's
	// logger, so TOXIN_LOGLEVEL governs them too.
	etcdOpts := etcdEnv.Options(o.hosts...)
	etcdOpts.Logger = c.log
	client, err := etcd.NewWithOptions(etcdOpts)
	if err != nil {
		return nil, err
	}
	c.client = client

	switch {
	case o.inheritDepth == 0:
		// A depth of zero disables inheritance.
		c.inherit = false
	case o.inheritPrefix != "":
		// Constructor-based inheritance fixes the parent at construction,
		// sharing this config's cluster connection.
		c.inherit = true
		c.parent = c.makeParent(o.inheritPrefix)
	default:
		c.inherit = o.inherit
	}

	if o.watch {
		c.Watch()
	}
	return c, nil
}

// Endpoints returns the resolved etcd member list the config is bound to,
// or an empty list when etcd is not configured.
func (c *Config) Endpoints() []string {
	if c.client == nil {
		return []string{}
	}
	return c.client.Endpoints()
}

// openFileCacheDir creates the file cache directory and opens a file in it,
// so an unusable cache location surfaces at construction.
func openFileCacheDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("Could not open toxin cache: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, ".toxin"), os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("Could not open toxin cache: %w", err)
	}
	return f.Close()
}

// normalizePrefix trims whitespace and slashes from the prefix and gives it
// exactly one trailing slash. A prefix that trims to nothing is the root
// "/". The prefix is lowercased unless case sensitivity is enabled.
func normalizePrefix(prefix string, caseSensitive bool) string {
	trimmed := strings.TrimSpace(prefix)
	trimmed = strings.Trim(trimmed, "/")
	if trimmed == "" {
		return "/"
	}
	if !caseSensitive {
		trimmed = strings.ToLower(trimmed)
	}
	return trimmed + "/"
}

// coerceKey lowercases a setting key unless case sensitivity is enabled.
func (c *Config) coerceKey(key string) string {
	if c.caseSensitive {
		return key
	}
	return strings.ToLower(key)
}

// etcdKey names the etcd key for a setting key: the coerced key joined to
// the prefix, in the slash-directory form.
func (c *Config) etcdKey(key string) string {
	return etcd.NormalizeKey(c.prefix + c.coerceKey(key))
}

// namespace is the etcd-side boundary of this config's namespace, with its
// leading slash: "/config/" for prefix "config/", "/" for the root prefix.
func (c *Config) namespace() string {
	if c.prefix == "/" {
		return "/"
	}
	return "/" + c.prefix
}

// stripKey removes the namespace from a full etcd key, reporting whether
// the key lies inside the namespace. The remainder keeps the stored case;
// callers case-coerce as their contract requires.
func (c *Config) stripKey(key string) (string, bool) {
	ns := c.namespace()
	if !strings.HasPrefix(key, ns) {
		return "", false
	}
	return strings.TrimPrefix(key, ns), true
}

// makeParent builds the parent configuration for an inherit prefix: the
// same cluster, cache, case sensitivity and inherit key, one unit of
// inherit depth consumed, inheriting further only with depth remaining. A
// no-etcd parent also reads the same file-cache directory under its prefix.
func (c *Config) makeParent(prefix string) *Config {
	depth := c.inheritDepth - 1
	p := &Config{
		prefix:        normalizePrefix(prefix, c.caseSensitive),
		client:        c.client,
		cacheOn:       c.cacheOn,
		caseSensitive: c.caseSensitive,
		allowClear:    c.allowClear,
		inheritKey:    c.inheritKey,
		inheritDepth:  depth,
		log:           c.log,
		cache:         map[string]any{},
		backing:       map[string]any{},
	}
	if c.fileCache != nil {
		p.fileCache = NewFileCache(p.prefix, c.fileCache.dir)
	}
	p.inherit = depth > 0
	return p
}

// inheritanceEnabled reports whether inheritance may be consulted. It uses
// the same lock as lazy parent resolution so a miss that disables inheritance
// cannot race another lookup or dump.
func (c *Config) inheritanceEnabled() bool {
	c.resolveMu.Lock()
	defer c.resolveMu.Unlock()
	return c.inherit
}

// loadLocalSource reads a no-etcd parent's file cache once. A missing file
// contributes no values; a read failure is returned without logging.
func (c *Config) loadLocalSource() error {
	c.localSourceOnce.Do(func() {
		if c.fileCache != nil {
			_, c.localSourceErr = c.readFileCache()
		}
	})
	return c.localSourceErr
}

// parentConfig returns the parent configuration, resolving it from the
// inherit key on the first lookup that needs it; the resolved parent is
// cached afterward. The inherit key is read from the config's own
// namespace, without consulting inheritance. A read the circuit breaker
// skips (etcd.Skipped) leaves inheritance enabled and the parent
// unresolved, so the next lookup that needs it retries. A missing or
// non-string inherit value, or a read that actually failed, disables
// inheritance for the rest of the config's life.
func (c *Config) parentConfig() *Config {
	p, _ := c.resolveParent()
	return p
}

func (c *Config) resolveParent() (*Config, error) {
	c.resolveMu.Lock()
	defer c.resolveMu.Unlock()
	if c.parent != nil || !c.inherit {
		return c.parent, nil
	}

	v, found, err := c.lookup(c.coerceKey(c.inheritKey), callConfig{
		cached:         true,
		cacheResult:    true,
		allowInherited: false,
	})
	switch {
	case etcd.Skipped(err):
		// The breaker skipped the read without reaching the cluster; leave
		// the parent unresolved so the next lookup that needs it retries.
		c.log.Warnf("Inheritance value skipped while etcd is failing: %v", err)
		return nil, err
	case err != nil:
		c.log.Warnf("Error getting inheritance value: %v", err)
		c.inherit = false
		return nil, err
	case !found:
		c.inherit = false
		return nil, nil
	default:
		prefix, ok := v.(string)
		if !ok {
			c.inherit = false
			break
		}
		c.parent = c.makeParent(prefix)
	}
	return c.parent, nil
}

// cachedValue returns a cached setting, reporting whether it was present.
func (c *Config) cachedValue(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.cache[key]
	return v, ok
}

// storeCached stores a backing setting read from etcd in both the cache
// and backing map.
func (c *Config) storeCached(key string, value any) {
	c.mutate([]string{key}, func() {
		c.cache[key] = value
		c.backing[key] = value
		delete(c.staleFileValues, key)
		delete(c.defaultKeys, key)
	})
}

// storeCachedFallback stores a default or inherited fallback in the cache,
// recording it in backing only when no backing value exists and no config
// file supplies the key, so a bypassing read never clobbers a file-shadowed
// backing entry. isDefault marks a Get default, which Lookup reports
// absent.
func (c *Config) storeCachedFallback(key string, value any, isDefault bool) {
	c.mutate([]string{key}, func() {
		c.cache[key] = value
		delete(c.staleFileValues, key)
		c.markDefault(key, isDefault)
		if _, exists := c.backing[key]; !exists && !c.isFileOverride(key) {
			c.backing[key] = value
		}
	})
}

// storeCachedIfAbsent stores a fallback without replacing a local setting
// written by Set or loaded from another source. isDefault marks a Get
// default, which Lookup reports absent.
func (c *Config) storeCachedIfAbsent(key string, value any, isDefault bool) {
	c.mutate([]string{key}, func() {
		if _, exists := c.cache[key]; !exists {
			c.cache[key] = value
			delete(c.staleFileValues, key)
			c.markDefault(key, isDefault)
			if _, hasBacking := c.backing[key]; !hasBacking && !c.isFileOverride(key) {
				c.backing[key] = value
			}
		}
	})
}

// markDefault records whether a key's cached value is a Get default. The
// caller holds c.mu.
func (c *Config) markDefault(key string, isDefault bool) {
	if !isDefault {
		delete(c.defaultKeys, key)
		return
	}
	if c.defaultKeys == nil {
		c.defaultKeys = map[string]struct{}{}
	}
	c.defaultKeys[key] = struct{}{}
}

// emptyCache empties the cache and forgets the active config-file
// overrides: Clear is an explicit in-process action and outranks the config
// files, so after it etcd watch events apply to every key again until the
// next load re-reads the files.
func (c *Config) emptyCache() {
	c.mutate(nil, func() {
		c.cache = map[string]any{}
		c.backing = map[string]any{}
		c.fileOverrides = nil
		c.staleFileValues = nil
		c.explicitKeys = nil
		c.defaultKeys = nil
	})
}

// cacheSnapshot copies the cache map.
func (c *Config) cacheSnapshot() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]any, len(c.cache))
	for k, v := range c.cache {
		out[k] = v
	}
	return out
}
