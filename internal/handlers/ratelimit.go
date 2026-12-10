package handlers

import (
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
)

type limitRule struct {
	key string
	max int
}

type rateLimiter struct {
	mu      sync.Mutex
	clock   func() time.Time
	window  time.Duration
	buckets map[string][]time.Time
}

func newRateLimiter(clock func() time.Time, window time.Duration) *rateLimiter {
	if clock == nil {
		clock = time.Now
	}
	return &rateLimiter{
		clock:   clock,
		window:  window,
		buckets: make(map[string][]time.Time),
	}
}

// allowAll atomically checks every non-empty rule in rules. If any bucket is at
// capacity, none of the buckets are incremented and the longest retry duration
// is returned.
func (rl *rateLimiter) allowAll(rules ...limitRule) (bool, time.Duration) {
	now := rl.clock()
	cutoff := now.Add(-rl.window)

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if len(rl.buckets) >= maxRateLimitBuckets {
		rl.pruneAllLocked(cutoff)
	}

	var maxRetry time.Duration
	for _, rule := range rules {
		if rule.key == "" || rule.max <= 0 {
			continue
		}
		active := pruneTimestamps(rl.buckets[rule.key], cutoff)
		if len(active) == 0 {
			delete(rl.buckets, rule.key)
		} else {
			rl.buckets[rule.key] = active
		}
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
		rl.buckets[rule.key] = append(rl.buckets[rule.key], now)
	}
	return true, 0
}

func (rl *rateLimiter) pruneAllLocked(cutoff time.Time) {
	for k, ts := range rl.buckets {
		active := pruneTimestamps(ts, cutoff)
		if len(active) == 0 {
			delete(rl.buckets, k)
		} else {
			rl.buckets[k] = active
		}
	}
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
