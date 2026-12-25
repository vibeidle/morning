package http

import (
	"container/list"
	"net/netip"
	"sync"
	"time"
)

// ipLimiter is an in-memory token bucket counted independently by client address; it resets on process restart and is not shared across instances.
// IPv6 addresses are grouped by /64 prefix. LRU eviction bounds bucket count, avoiding unbounded memory and O(n) scans.
type ipLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[string]*bucketEntry
	lru     *list.List
	now     func() time.Time
}

type bucketEntry struct {
	key    string
	tokens float64
	last   time.Time
	elem   *list.Element
}

// maxLimiterBuckets limits the number of tracked addresses; evict the LRU bucket when exceeded.
const maxLimiterBuckets = 10000

// newIPLimiter replenishes rate tokens per second, accumulating at most burst tokens.
func newIPLimiter(rate, burst float64) *ipLimiter {
	return &ipLimiter{
		rate:    rate,
		burst:   burst,
		buckets: make(map[string]*bucketEntry),
		lru:     list.New(),
		now:     time.Now,
	}
}

// normalizeIP groups IPv6 addresses by /64 prefix and leaves IPv4 unchanged.
func normalizeIP(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return ip
}

// Allow consumes one token for key, returning false when insufficient tokens remain.
func (l *ipLimiter) Allow(key string) bool {
	key = normalizeIP(key)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= maxLimiterBuckets {
			l.evictLRU()
		}
		b = &bucketEntry{key: key, tokens: l.burst, last: now}
		b.elem = l.lru.PushFront(b)
		l.buckets[key] = b
	} else {
		l.lru.MoveToFront(b.elem)
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// evictLRU removes the least recently used bucket.
func (l *ipLimiter) evictLRU() {
	back := l.lru.Back()
	if back != nil {
		entry := back.Value.(*bucketEntry)
		delete(l.buckets, entry.key)
		l.lru.Remove(back)
	}
}
