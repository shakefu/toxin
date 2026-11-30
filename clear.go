package toxin

import (
	"context"
	"errors"

	"github.com/shakefu/toxin/internal/etcd"
)

// Clear recursively deletes the prefix namespace from etcd and empties the
// cache. Deleting the etcd namespace requires WithAllowClear(true); without
// it Clear fails with "clear() is not allowed on this instance". CacheOnly(true)
// and instances without etcd always just empty the cache.
//
// With cacheOnly the cache alone is emptied and etcd is untouched. A
// namespace that is already empty (or deletes nothing) succeeds without
// error, drops active config-file overrides and file-derived cached
// values, and leaves other cached values as they are; the entire cache is
// emptied when cacheOnly is set or the namespace delete removed entries.
// Without configured etcd, Clear empties the cache without a namespace
// delete, regardless of allowClear.
func (c *Config) Clear(opts ...CallOption) error {
	o := clearDefaults(opts)

	if o.cacheOnly {
		c.emptyCache()
		return nil
	}

	if c.client == nil {
		c.emptyCache()
		return nil
	}
	if !c.allowClear {
		return errors.New("clear() is not allowed on this instance")
	}

	_, count, err := c.client.Delete(context.Background(), c.prefix, true)
	if err != nil {
		if etcd.IsNotFound(err) {
			// The namespace is already empty; Clear still outranks the
			// config files.
			c.dropFileOverrides()
			return nil
		}
		return err
	}
	if count > 0 {
		c.emptyCache()
	} else {
		// Nothing was deleted; Clear still outranks the config files.
		c.dropFileOverrides()
	}
	return nil
}
