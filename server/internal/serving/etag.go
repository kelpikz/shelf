package serving

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"
)

const defaultETagCacheSize = 4096

type etagEntry struct {
	key  string
	etag string
}

// etagCache caches per-file content-hash ETags keyed by (site version, file
// name). Because each upload creates an immutable folder version, entries never
// become stale; a bounded LRU keeps memory usage fixed.
type etagCache struct {
	mu    sync.Mutex
	max   int
	order *list.List
	items map[string]*list.Element
}

func newETagCache(max int) *etagCache {
	if max <= 0 {
		max = defaultETagCacheSize
	}
	return &etagCache{
		max:   max,
		order: list.New(),
		items: make(map[string]*list.Element),
	}
}

// get returns the strong content-hash ETag for f, using the cache when
// available and rewinding f to offset 0 after hashing on a miss.
func (c *etagCache) get(version, name string, f *os.File) (string, error) {
	key := version + "\x00" + name
	if c != nil {
		c.mu.Lock()
		if el, ok := c.items[key]; ok {
			c.order.MoveToFront(el)
			etag := el.Value.(etagEntry).etag
			c.mu.Unlock()
			return etag, nil
		}
		c.mu.Unlock()
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`

	if c != nil {
		c.mu.Lock()
		if el, ok := c.items[key]; ok {
			c.order.MoveToFront(el)
		} else {
			if c.order.Len() >= c.max {
				if oldest := c.order.Back(); oldest != nil {
					c.order.Remove(oldest)
					delete(c.items, oldest.Value.(etagEntry).key)
				}
			}
			c.items[key] = c.order.PushFront(etagEntry{key: key, etag: etag})
		}
		c.mu.Unlock()
	}
	return etag, nil
}
