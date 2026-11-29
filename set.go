package toxin

import (
	"context"

	"github.com/shakefu/toxin/internal/etcd"
)

// Set stores value under the setting key. With etcd configured, a string
// value is stored verbatim and any other JSON-encodable value as its JSON
// encoding; the key is lowercased and written under the prefix unless case
// sensitivity is enabled. With cacheOnly or no configured etcd, the cache
// alone is written — and nothing at all when caching is disabled. Otherwise
// etcd is written first and the cache updated only after the write succeeds.
// Every path validates JSON encodability first. WithTTL grants an etcd key a
// lease that expires it that many seconds after the write; it has no effect
// without etcd.
// Set writes a setting to etcd when configured and to the cache. It is an
// explicit in-process write: on a key a config file supplies, it is
// recorded as an explicit override that later loads without a re-read keep,
// even when it writes the value the file holds.
func (c *Config) Set(key string, value any, opts ...CallOption) error {
	return c.set(key, value, setDefaults(opts), true)
}

// set performs Set; explicit records the write as an explicit override of
// a config-file key. A load's own write-through is not explicit.
func (c *Config) set(key string, value any, o callConfig, explicit bool) error {
	k := c.coerceKey(key)

	encoded, err := etcd.EncodeValue(value)
	if err != nil {
		return err
	}

	if o.cacheOnly || c.client == nil {
		if c.cacheOn {
			c.storeSet(k, value, explicit)
		}
		return nil
	}

	if _, err := c.client.Put(context.Background(), c.etcdKey(k), encoded, o.ttl); err != nil {
		return err
	}
	if c.cacheOn {
		c.storeSet(k, value, explicit)
	}
	return nil
}
