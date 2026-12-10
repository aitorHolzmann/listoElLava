package handlers

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRateLimiter_EnforcesHardBucketCapAndKeyLengthWithinActiveWindow(t *testing.T) {
	now := time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)
	rl := newRateLimiter(func() time.Time { return now }, authRateLimitWindow)

	// Push more distinct keys than maxRateLimitBuckets within the same active 5m window.
	for i := 0; i < maxRateLimitBuckets+512; i++ {
		_, _ = rl.allowAll(
			limitRule{key: "login:ip:10.0." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256), max: loginMaxPerIP},
			limitRule{key: loginEmailRateKey("user" + strconv.Itoa(i) + "@example.com"), max: loginMaxPerEmail},
		)
	}

	rl.mu.Lock()
	gotBuckets := len(rl.buckets)
	rl.mu.Unlock()

	if gotBuckets > maxRateLimitBuckets {
		t.Fatalf("len(rl.buckets) = %d, want <= %d (hard memory bound violated)", gotBuckets, maxRateLimitBuckets)
	}

	// Oversized email input must produce a bounded-length rate limit key.
	hugeEmail := strings.Repeat("a", 32*1024) + "@example.com"
	k := loginEmailRateKey(hugeEmail)
	if len(k) > 256 {
		t.Fatalf("len(loginEmailRateKey(huge)) = %d, want <= 256", len(k))
	}
}
