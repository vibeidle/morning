package scan

import (
	"container/list"
	"sync"
)

type lruEntry[K comparable, V any] struct {
	key   K
	value V
	bytes int64
}

// ByteLRU is a simple, thread-safe byte-budget LRU cache for warm provider reducer states (C6).
type ByteLRU[K comparable, V any] struct {
	mu       sync.Mutex
	maxBytes int64
	used     int64
	ll       *list.List
	items    map[K]*list.Element
}

// NewByteLRU creates a ByteLRU with the given byte budget (<= 0 disables caching).
func NewByteLRU[K comparable, V any](maxBytes int64) *ByteLRU[K, V] {
	return &ByteLRU[K, V]{
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[K]*list.Element),
	}
}

// Get retrieves an item and promotes it to most-recently-used.
func (c *ByteLRU[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(*lruEntry[K, V]).value, true
	}
	var zero V
	return zero, false
}

// Put stores or updates an item, evicting least-recently-used entries until total bytes <= maxBytes.
func (c *ByteLRU[K, V]) Put(key K, value V, sizeBytes int64) {
	c.put(key, value, sizeBytes, true)
}

// PutIfRoom stores an item only if it fits within the remaining budget without evicting existing entries.
// Used during mtime-DESC cold builds so older sessions never evict the newest active sessions from the warm cache.
func (c *ByteLRU[K, V]) PutIfRoom(key K, value V, sizeBytes int64) {
	c.put(key, value, sizeBytes, false)
}

func (c *ByteLRU[K, V]) put(key K, value V, sizeBytes int64, evict bool) {
	if c.maxBytes <= 0 {
		return
	}
	if sizeBytes < 1 {
		sizeBytes = 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sizeBytes > c.maxBytes {
		if el, ok := c.items[key]; ok {
			c.removeLocked(el)
		}
		return
	}
	if el, ok := c.items[key]; ok {
		ent := el.Value.(*lruEntry[K, V])
		c.used += sizeBytes - ent.bytes
		ent.value = value
		ent.bytes = sizeBytes
		c.ll.MoveToFront(el)
	} else {
		if !evict && c.used+sizeBytes > c.maxBytes {
			return
		}
		ent := &lruEntry[K, V]{key: key, value: value, bytes: sizeBytes}
		el := c.ll.PushFront(ent)
		c.items[key] = el
		c.used += sizeBytes
	}
	for c.used > c.maxBytes && c.ll.Len() > 0 {
		c.removeLocked(c.ll.Back())
	}
}

// Delete removes one key from the cache.
func (c *ByteLRU[K, V]) Delete(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.removeLocked(el)
	}
}

// Clear empties the cache.
func (c *ByteLRU[K, V]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	clear(c.items)
	c.used = 0
}

// UsedBytes returns the current retained byte budget.
func (c *ByteLRU[K, V]) UsedBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used
}

func (c *ByteLRU[K, V]) removeLocked(el *list.Element) {
	c.ll.Remove(el)
	ent := el.Value.(*lruEntry[K, V])
	delete(c.items, ent.key)
	c.used -= ent.bytes
}
