package api

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// Rate limits for the maker's quote endpoints, per client. A client is the
// remote address of the connection; over Session Router or Tor that is the
// address the router maps the caller to, so the limit is per caller as far as
// the transport can tell. Behind a reverse proxy all clients share one address,
// and the limit becomes a global one.
const (
	DefaultQuotesPerMinute = 30 // GET /v1/quote
	DefaultSwapsPerMinute  = 6  // POST /v1/swaps (each reserves XMR until the quote expires)
)

// rateLimiter is a token bucket per client: perMin tokens a minute, burst
// perMin/3 (at least 1).
type rateLimiter struct {
	mu      sync.Mutex
	perMin  int
	buckets map[string]*bucket
	now     func() time.Time
	sweepAt time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newRateLimiter(perMin int) *rateLimiter {
	return &rateLimiter{perMin: perMin, buckets: map[string]*bucket{}, now: time.Now}
}

func (l *rateLimiter) burst() float64 { return float64(max(l.perMin/3, 1)) }

// allow takes one token for client, or reports false if it has none left.
func (l *rateLimiter) allow(client string) bool {
	if l == nil || l.perMin <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.After(l.sweepAt) { // drop idle clients now and then
		for k, b := range l.buckets {
			if now.Sub(b.at) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.sweepAt = now.Add(time.Minute)
	}
	b := l.buckets[client]
	if b == nil {
		b = &bucket{tokens: l.burst(), at: now}
		l.buckets[client] = b
	}
	b.tokens = min(l.burst(), b.tokens+now.Sub(b.at).Minutes()*float64(l.perMin))
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limiters returns the quote and swap limiters, made on first use from
// QuotesPerMinute and SwapsPerMinute (0 = default, negative = off).
func (s *Service) limiters() (quote, swaps *rateLimiter) {
	s.limOnce.Do(func() {
		pick := func(v, def int) int {
			if v == 0 {
				return def
			}
			return v
		}
		s.quoteLim = newRateLimiter(pick(s.QuotesPerMinute, DefaultQuotesPerMinute))
		s.swapLim = newRateLimiter(pick(s.SwapsPerMinute, DefaultSwapsPerMinute))
	})
	return s.quoteLim, s.swapLim
}
