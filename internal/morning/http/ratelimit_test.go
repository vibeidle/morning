package http

import (
	"fmt"
	"testing"
	"time"
)

func TestIPLimiter(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	limiter := newIPLimiter(1.0, 3.0)
	limiter.now = func() time.Time { return now }

	if !limiter.Allow("192.0.2.1") {
		t.Error("expected first Allow to succeed")
	}
	if !limiter.Allow("192.0.2.1") {
		t.Error("expected second Allow to succeed")
	}
	if !limiter.Allow("192.0.2.1") {
		t.Error("expected third Allow to succeed")
	}
	if limiter.Allow("192.0.2.1") {
		t.Error("expected fourth Allow to fail")
	}

	now = now.Add(1 * time.Second)
	if !limiter.Allow("192.0.2.1") {
		t.Error("expected Allow after 1s to succeed")
	}
	if limiter.Allow("192.0.2.1") {
		t.Error("expected second Allow after 1s to fail")
	}

	if !limiter.Allow("192.0.2.2") {
		t.Error("expected different IP to have its own tokens")
	}
}

func TestIPLimiterIPv6Aggregation(t *testing.T) {
	t.Parallel()
	limiter := newIPLimiter(1.0, 2.0)
	limiter.now = func() time.Time { return time.Unix(1000, 0) }

	if !limiter.Allow("2001:db8:1234:5678::1") {
		t.Error("expected first address to succeed")
	}
	if !limiter.Allow("2001:db8:1234:5678::2") {
		t.Error("expected second address in same /64 to succeed")
	}
	if limiter.Allow("2001:db8:1234:5678::abcd") {
		t.Error("expected third address in same /64 to fail")
	}

	if !limiter.Allow("2001:db8:1234:9999::1") {
		t.Error("expected different /64 to have its own tokens")
	}

	if !limiter.Allow("192.0.2.1") {
		t.Error("expected IPv4 to have its own tokens")
	}
	if !limiter.Allow("192.0.2.2") {
		t.Error("expected different IPv4 to have its own tokens")
	}
}

func TestIPLimiterLRUEviction(t *testing.T) {
	t.Parallel()
	limiter := newIPLimiter(10.0, 1.0)
	limiter.now = func() time.Time { return time.Unix(1000, 0) }

	for i := range maxLimiterBuckets {
		a := 10
		b := (i / 256 / 256) % 256
		c := (i / 256) % 256
		d := i % 256
		key := fmt.Sprintf("%d.%d.%d.%d", a, b, c, d)
		if !limiter.Allow(key) {
			t.Fatalf("fresh IP %s has no token", key)
		}
	}

	if limiter.Allow("10.0.0.0") {
		t.Fatal("exhausted first bucket refilled without time advancing")
	}
	limiter.Allow("192.0.2.250")
	if limiter.Allow("10.0.0.0") {
		t.Error("recently touched bucket was evicted")
	}
	if !limiter.Allow("10.0.0.1") {
		t.Error("least recently used bucket was not evicted and recreated")
	}
}
