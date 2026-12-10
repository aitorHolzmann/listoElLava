package handlers

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	authRateLimitWindow = 5 * time.Minute
	loginMaxPerIP       = 20
	loginMaxPerEmail    = 10
	passwordMaxPerUser  = 5
	passwordMaxPerIP    = 15
	maxRateLimitBuckets = 4096
	maxRawEmailKeyBytes = 128
)

type limitRule struct {
	key string
	max int
}

type rateBucket struct {
	key string
	ts  []time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	clock   func() time.Time
	window  time.Duration
	order   *list.List // front = most recently used, back = least recently used
	buckets map[string]*list.Element
}

func newRateLimiter(clock func() time.Time, window time.Duration) *rateLimiter {
	if clock == nil {
		clock = time.Now
	}
	return &rateLimiter{
		clock:   clock,
		window:  window,
		order:   list.New(),
		buckets: make(map[string]*list.Element),
	}
}

// allowAll atomically checks every non-empty rule in rules. If any bucket is at
// capacity, none of the buckets are incremented and the longest retry duration
// is returned. Bucket count is strictly bounded to maxRateLimitBuckets via O(1)
// tail expiration and LRU eviction.
func (rl *rateLimiter) allowAll(rules ...limitRule) (bool, time.Duration) {
	now := rl.clock()
	cutoff := now.Add(-rl.window)

	rl.mu.Lock()
	defer rl.mu.Unlock()

	var maxRetry time.Duration
	for _, rule := range rules {
		if rule.key == "" || rule.max <= 0 {
			continue
		}
		elem, exists := rl.buckets[rule.key]
		if !exists {
			continue
		}
		b := elem.Value.(*rateBucket)
		active := pruneTimestamps(b.ts, cutoff)
		if len(active) == 0 {
			rl.removeLocked(elem)
			continue
		}
		b.ts = active
		if len(active) >= rule.max {
			retry := active[0].Add(rl.window).Sub(now)
			if retry < time.Second {
				retry = time.Second
			}
			if retry > maxRetry {
				maxRetry = retry
			}
		}
	}
	if maxRetry > 0 {
		return false, maxRetry
	}

	for _, rule := range rules {
		if rule.key == "" || rule.max <= 0 {
			continue
		}
		if elem, exists := rl.buckets[rule.key]; exists {
			b := elem.Value.(*rateBucket)
			b.ts = append(b.ts, now)
			rl.order.MoveToFront(elem)
			continue
		}
		rl.evictForInsertLocked(cutoff)
		b := &rateBucket{key: rule.key, ts: []time.Time{now}}
		elem := rl.order.PushFront(b)
		rl.buckets[rule.key] = elem
	}
	return true, 0
}

func (rl *rateLimiter) evictForInsertLocked(cutoff time.Time) {
	// Opportunistically drop expired buckets from the LRU tail.
	for back := rl.order.Back(); back != nil; {
		b := back.Value.(*rateBucket)
		if len(b.ts) > 0 && b.ts[len(b.ts)-1].After(cutoff) {
			break
		}
		prev := back.Prev()
		rl.removeLocked(back)
		back = prev
	}
	// Enforce strict hard cap in O(1) if active buckets still fill capacity.
	for len(rl.buckets) >= maxRateLimitBuckets {
		back := rl.order.Back()
		if back == nil {
			break
		}
		rl.removeLocked(back)
	}
}

func (rl *rateLimiter) removeLocked(elem *list.Element) {
	b := elem.Value.(*rateBucket)
	delete(rl.buckets, b.key)
	rl.order.Remove(elem)
}

func pruneTimestamps(ts []time.Time, cutoff time.Time) []time.Time {
	idx := 0
	for idx < len(ts) && !ts[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return ts
	}
	if idx >= len(ts) {
		return nil
	}
	return append([]time.Time(nil), ts[idx:]...)
}

func loginEmailRateKey(rawEmail string) string {
	norm := strings.ToLower(strings.TrimSpace(rawEmail))
	if norm == "" {
		return ""
	}
	if len(norm) > maxRawEmailKeyBytes {
		sum := sha256.Sum256([]byte(norm))
		return "login:email:sha256:" + hex.EncodeToString(sum[:])
	}
	return "login:email:" + norm
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func retryAfterHeaderValue(d time.Duration) string {
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}

const rateLimitExceededMessage = "Demasiados intentos. Esperá unos minutos antes de volver a intentar."

func writeRateLimitExceeded(w http.ResponseWriter, r *http.Request, retryAfter time.Duration, renderFullPage func()) {
	w.Header().Set("Retry-After", retryAfterHeaderValue(retryAfter))
	if isHTMX(r) {
		if _, ok := UserFromContext(r.Context()); ok {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Vary", "Cookie")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`<p role="alert">` + rateLimitExceededMessage + `</p>`))
		return
	}
	renderFullPage()
}
