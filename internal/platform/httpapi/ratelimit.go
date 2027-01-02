package httpapi

import (
	"container/list"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// InFlightMiddleware bounds concurrent in-flight requests using a semaphore.
// When the limit is reached and waitTimeout expires, it responds with
// 503 Service Unavailable and a canonical JSON error envelope.
//
// Requests matching any path in exemptPaths (defaulting to /healthz and
// /readyz when none are provided) bypass shedding so liveness and readiness
// probes stay responsive under saturation.
func InFlightMiddleware(maxInFlight int, waitTimeout time.Duration, exemptPaths ...string) func(http.Handler) http.Handler {
	if maxInFlight <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	if len(exemptPaths) == 0 {
		exemptPaths = []string{"/healthz", "/readyz"}
	}
	exempt := make(map[string]struct{}, len(exemptPaths))
	for _, p := range exemptPaths {
		exempt[p] = struct{}{}
	}
	sem := make(chan struct{}, maxInFlight)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := exempt[r.URL.Path]; ok {
				next.ServeHTTP(w, r)
				return
			}

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
				next.ServeHTTP(w, r)
				return
			default:
			}

			if waitTimeout > 0 {
				timer := time.NewTimer(waitTimeout)
				defer timer.Stop()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
					next.ServeHTTP(w, r)
					return
				case <-timer.C:
				case <-r.Context().Done():
					return
				}
			}

			w.Header().Set("Retry-After", "1")
			WriteError(w, r, http.StatusServiceUnavailable, "service_unavailable", "server is at capacity, please retry")
		})
	}
}

// RateLimitConfig configures a single-instance, bounded token-bucket limiter.
//
// Because state lives in process memory, limits apply per instance rather than
// globally across multiple replicas.
type RateLimitConfig struct {
	// RPS is the steady-state refill rate in requests per second.
	// A value <= 0 disables rate limiting.
	RPS float64
	// Burst is the maximum tokens available immediately.
	// A value <= 0 disables rate limiting.
	Burst int
	// MaxEntries bounds tracked client/tenant keys via LRU eviction.
	// Defaults to 4096 when <= 0.
	MaxEntries int
	// KeyFunc extracts the rate-limit key from the request.
	// Defaults to ClientIP with TrustedProxies when nil.
	KeyFunc func(*http.Request) string
	// TrustedProxies lists proxy CIDRs allowed to supply X-Forwarded-For.
	// When empty, X-Forwarded-For is ignored.
	TrustedProxies []netip.Prefix
	// ExemptPaths lists URL paths that bypass rate limiting.
	ExemptPaths []string
	// Now provides the current time; defaults to time.Now.
	Now func() time.Time
}

type tokenBucketEntry struct {
	key    string
	tokens float64
	last   time.Time
}

// RateLimiter is a concurrency-safe, bounded-memory token-bucket rate limiter.
type RateLimiter struct {
	mu      sync.Mutex
	rps     float64
	burst   float64
	maxEnt  int
	now     func() time.Time
	keyFunc func(*http.Request) string
	exempt  map[string]struct{}
	entries map[string]*list.Element
	lru     *list.List
}

// NewRateLimiter constructs a RateLimiter from cfg.
func NewRateLimiter(cfg RateLimitConfig) *RateLimiter {
	maxEnt := cfg.MaxEntries
	if maxEnt <= 0 {
		maxEnt = 4096
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	keyFunc := cfg.KeyFunc
	if keyFunc == nil {
		trusted := append([]netip.Prefix(nil), cfg.TrustedProxies...)
		keyFunc = func(r *http.Request) string {
			return ClientIP(r, trusted)
		}
	}
	exempt := make(map[string]struct{}, len(cfg.ExemptPaths))
	for _, p := range cfg.ExemptPaths {
		exempt[p] = struct{}{}
	}
	return &RateLimiter{
		rps:     cfg.RPS,
		burst:   float64(cfg.Burst),
		maxEnt:  maxEnt,
		now:     now,
		keyFunc: keyFunc,
		exempt:  exempt,
		entries: make(map[string]*list.Element, min(maxEnt, 256)),
		lru:     list.New(),
	}
}

// Len returns the number of currently tracked keys.
func (rl *RateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.entries)
}

// Allow checks whether key may proceed and returns the suggested Retry-After
// duration in whole seconds when rejected.
func (rl *RateLimiter) Allow(key string) (bool, int) {
	if rl.rps <= 0 || rl.burst <= 0 {
		return true, 0
	}
	now := rl.now()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if elem, ok := rl.entries[key]; ok {
		rl.lru.MoveToFront(elem)
		e := elem.Value.(*tokenBucketEntry)
		elapsed := now.Sub(e.last).Seconds()
		if elapsed > 0 {
			e.tokens = math.Min(rl.burst, e.tokens+elapsed*rl.rps)
			e.last = now
		}
		if e.tokens >= 1.0 {
			e.tokens -= 1.0
			return true, 0
		}
		deficit := 1.0 - e.tokens
		retry := int(math.Ceil(deficit / rl.rps))
		if retry < 1 {
			retry = 1
		}
		return false, retry
	}

	if rl.lru.Len() >= rl.maxEnt {
		oldest := rl.lru.Back()
		if oldest != nil {
			rl.lru.Remove(oldest)
			delete(rl.entries, oldest.Value.(*tokenBucketEntry).key)
		}
	}
	entry := &tokenBucketEntry{
		key:    key,
		tokens: rl.burst - 1.0,
		last:   now,
	}
	elem := rl.lru.PushFront(entry)
	rl.entries[key] = elem
	return true, 0
}

// Middleware wraps next with token-bucket rate limiting.
func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	if rl.rps <= 0 || rl.burst <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := rl.exempt[r.URL.Path]; ok {
			next.ServeHTTP(w, r)
			return
		}
		key := rl.keyFunc(r)
		allowed, retryAfter := rl.Allow(key)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			WriteError(w, r, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ClientIP returns the client IP address from r.RemoteAddr. X-Forwarded-For is
// only consulted when RemoteAddr falls within one of trustedProxies.
func ClientIP(r *http.Request, trustedProxies []netip.Prefix) string {
	remote := stripPort(r.RemoteAddr)
	if len(trustedProxies) > 0 {
		if remoteAddr, err := netip.ParseAddr(remote); err == nil {
			for _, p := range trustedProxies {
				if p.Contains(remoteAddr) {
					if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
						first := strings.TrimSpace(strings.Split(xff, ",")[0])
						if parsed, err := netip.ParseAddr(first); err == nil {
							return parsed.String()
						}
					}
					break
				}
			}
		}
	}
	return remote
}

func stripPort(addr string) string {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil {
		return host
	}
	return strings.TrimSpace(addr)
}
