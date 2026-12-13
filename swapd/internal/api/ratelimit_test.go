package api

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterPerClient(t *testing.T) {
	l := newRateLimiter(6) // burst 2
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	if !l.allow("a") || !l.allow("a") || l.allow("a") {
		t.Fatal("burst of 2 then refuse")
	}
	if !l.allow("b") {
		t.Fatal("another client has its own bucket")
	}
	now = now.Add(10 * time.Second) // 6/min = one token per 10 s
	if !l.allow("a") || l.allow("a") {
		t.Fatal("one token back after 10 s")
	}
	if off := newRateLimiter(-1); !off.allow("a") || !off.allow("a") || !off.allow("a") {
		t.Fatal("negative = no limit")
	}
}

// /v1/quote and /v1/swaps answer 429 once a client is over its limit, before
// any quote work.
func TestMakerRateLimitsQuoteAndSwaps(t *testing.T) {
	m := &Maker{Service: Service{QuotesPerMinute: 3, SwapsPerMinute: 3}} // burst 1 each
	do := func(method, path, remote string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = remote
		m.ServeHTTP(w, r)
		return w.Code
	}
	// The first request is let through (and fails later for lack of input).
	if c := do("GET", "/v1/quote", "10.0.0.1:1000"); c == 429 {
		t.Fatal("first quote limited")
	}
	if c := do("GET", "/v1/quote", "10.0.0.1:1001"); c != 429 {
		t.Fatalf("second quote from the same client: %d", c)
	}
	if c := do("GET", "/v1/quote", "10.0.0.2:1000"); c == 429 {
		t.Fatal("other client limited")
	}
	if c := do("POST", "/v1/swaps", "10.0.0.1:1000"); c == 429 {
		t.Fatal("swaps share the quote bucket")
	}
	if c := do("POST", "/v1/swaps", "10.0.0.1:1000"); c != 429 {
		t.Fatalf("second swap request: %d", c)
	}
}
