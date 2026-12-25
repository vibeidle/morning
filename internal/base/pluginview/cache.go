package pluginview

import (
	"container/list"
	"sync"
)

// Cache is a bounded LRU of verified prepared documents keyed only by their content digest.
// A key is never a mutable locator such as a file ID, so replaced bytes cannot be served from it.
type Cache struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int
	size       int
	order      *list.List
	items      map[string]*list.Element
}

type cacheEntry struct {
	key   string
	value *PreparedDocument
	bytes int
}

// NewCache bounds both the number of documents and their total bytes; a larger single document is not cached.
func NewCache(maxEntries, maxBytes int) *Cache {
	return &Cache{maxEntries: maxEntries, maxBytes: maxBytes, order: list.New(), items: map[string]*list.Element{}}
}

// Size returns the currently accounted total byte size across all cached documents, including cached gzip variants.
func (c *Cache) Size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

// Get returns a cached prepared document and marks it most recently used.
func (c *Cache) Get(key string) (*PreparedDocument, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.items[key]
	if !ok {
		return nil, false
	}
	entry := element.Value.(*cacheEntry)
	c.order.MoveToFront(element)
	if newSize := entry.value.ByteSize(); newSize != entry.bytes {
		c.size += newSize - entry.bytes
		entry.bytes = newSize
		c.evictLocked()
	}
	return entry.value, true
}

// Add stores a prepared document under its digest and evicts the least recently used entries beyond the bounds.
func (c *Cache) Add(key string, value *PreparedDocument) {
	if value == nil {
		return
	}
	size := value.ByteSize()
	if size > c.maxBytes {
		return
	}
	c.mu.Lock()
	if element, ok := c.items[key]; ok {
		entry := element.Value.(*cacheEntry)
		c.size += size - entry.bytes
		entry.value = value
		entry.bytes = size
		c.order.MoveToFront(element)
	} else {
		c.items[key] = c.order.PushFront(&cacheEntry{key: key, value: value, bytes: size})
		c.size += size
	}
	c.evictLocked()
	c.mu.Unlock()
	value.addGrowListener(func() { c.reconcile(key, value) })
	c.reconcile(key, value)
}

func (c *Cache) reconcile(key string, doc *PreparedDocument) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.items[key]
	if !ok {
		return
	}
	entry := element.Value.(*cacheEntry)
	if entry.value != doc {
		return
	}
	newSize := doc.ByteSize()
	if newSize == entry.bytes {
		return
	}
	c.size += newSize - entry.bytes
	entry.bytes = newSize
	c.evictLocked()
}

func (c *Cache) evictLocked() {
	for c.order.Len() > c.maxEntries || c.size > c.maxBytes {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		entry := oldest.Value.(*cacheEntry)
		c.order.Remove(oldest)
		delete(c.items, entry.key)
		c.size -= entry.bytes
	}
}
