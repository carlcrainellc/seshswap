package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"math/big"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/store"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

func revEngine(t *testing.T) *swap.Engine {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s"), "test")
	if err != nil {
		t.Fatal(err)
	}
	eng := &swap.Engine{Role: swap.Maker, Store: st, Policy: swap.DefaultPolicy()}
	if err := eng.Load(); err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestReverseQuoteSignature(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	id := &Identity{Key: priv}
	r := &SwapResponse{ID: strings.Repeat("a", 32), Claimer: eth.Address{1}, Owner: eth.Address{2}, XMR: 7, D1: 5000,
		D2: 3600, MinConfs: 10, Grace: 21600, Expires: 99, XmrLockBy: 1500, GasDrip: big.NewInt(5)}
	v := big.NewInt(1e17)
	r.MakerID = id.ID()
	r.Sig = signHex(priv, reverseQuoteBytes(r, v))
	if err := verifyReverseQuote(r, v); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*SwapResponse){
		"xmr":     func(x *SwapResponse) { x.XMR++ },
		"owner":   func(x *SwapResponse) { x.Owner = eth.Address{3} },
		"claimer": func(x *SwapResponse) { x.Claimer = eth.Address{3} },
		"lockBy":  func(x *SwapResponse) { x.XmrLockBy++ },
		"drip":    func(x *SwapResponse) { x.GasDrip = big.NewInt(6) },
	} {
		c := *r
		mut(&c)
		if verifyReverseQuote(&c, v) == nil {
			t.Fatalf("%s changed but the signature still verifies", name)
		}
	}
	// a forward-direction signature never verifies as a reverse one
	r.Sig = signHex(priv, quoteBytes(r, v, r.Owner))
	if verifyReverseQuote(r, v) == nil {
		t.Fatal("cross-direction signature accepted")
	}
}

func TestCheckReverseTerms(t *testing.T) {
	e := &swap.Engine{Policy: swap.Policy{Margin: 1800, MinGrace: 6 * 3600}}
	p := ReverseParams{MaxXMR: 1000}
	ok := func(xmr, d1, d2, confs, grace, lockBy uint64) error {
		return CheckReverseTerms(e, p, xmr, d1, d2, confs, grace, lockBy)
	}
	if err := ok(1000, 7200, 3600, 10, 6*3600, 1500); err != nil {
		t.Fatal(err)
	}
	bad := map[string]error{
		"too much XMR":       ok(1001, 7200, 3600, 10, 6*3600, 1500),
		"few confirmations":  ok(1000, 7200, 3600, 9, 6*3600, 1500),
		"t1 too long":        ok(1000, 9*3600, 3600, 10, 6*3600, 1500),
		"claim window short": ok(1000, 7200, 3000, 10, 6*3600, 1500),
		"grace short":        ok(1000, 7200, 3600, 10, 3600, 1500),
		"lock window short":  ok(1000, 7200, 3600, 10, 6*3600, eth.LockIn),
		"lock window > t1":   ok(1000, 7200, 3600, 10, 6*3600, 7200),
	}
	for name, err := range bad {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestClientIDHashesAddress(t *testing.T) {
	a, b := clientID("10.0.0.1"), clientID("10.0.0.2")
	if a == b || a != clientID("10.0.0.1") || strings.Contains(a, "10.0") || len(a) != 16 {
		t.Fatalf("clientID %q %q", a, b)
	}
}

func TestReverseLimits(t *testing.T) {
	eng := revEngine(t)
	m := &Maker{Engine: eng, Offer: Offer{Reverse: &ReverseOffer{Max: big.NewInt(100)}}}
	add := func(id, client string, v int64, seen uint64) {
		t.Helper()
		if err := eng.Add(&swap.Record{ID: strings.Repeat(id, 32), Role: swap.Taker, Phase: swap.TLocked,
			Direction: swap.DirXmr2Eth, Client: client, Value: big.NewInt(v), XMR: 10, XmrSeenAmt: seen}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.checkReverseLimits(big.NewInt(100), "c1"); err != nil {
		t.Fatal(err)
	}
	if m.checkReverseLimits(big.NewInt(101), "c1") == nil {
		t.Fatal("per-taker cap (default Max) not applied")
	}
	add("a", "c1", 60, 10)
	if m.checkReverseLimits(big.NewInt(50), "c1") == nil {
		t.Fatal("per-taker cap across open swaps not applied")
	}
	if err := m.checkReverseLimits(big.NewInt(50), "c2"); err != nil {
		t.Fatalf("another taker: %v", err)
	}
	add("b", "c2", 100, 10)
	if m.checkReverseLimits(big.NewInt(50), "c3") == nil {
		t.Fatal("total cap (default 2 x Max) not applied")
	}
	m.Offer.Reverse.MaxExposure = big.NewInt(1000)
	add("c", "c3", 1, 0)
	add("d", "c4", 1, 0)
	if m.checkReverseLimits(big.NewInt(1), "c5") == nil {
		t.Fatal("unfunded cap (default 2) not applied")
	}
	m.Offer.Reverse.MaxUnfunded = 3
	if err := m.checkReverseLimits(big.NewInt(1), "c5"); err != nil {
		t.Fatal(err)
	}
}

func TestQuoteDirectionParam(t *testing.T) {
	eng := revEngine(t)
	m := &Maker{Engine: eng, Offer: Offer{Min: big.NewInt(1), Max: big.NewInt(10)}, Service: Service{QuotesPerMinute: -1}}
	for q, want := range map[string]int{
		"/v1/quote?value=5&direction=sideways": 400,
		"/v1/quote?value=5&direction=xmr2eth":  422, // no reverse offer
	} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", q, nil))
		if w.Code != want {
			t.Fatalf("%s: %d, want %d (%s)", q, w.Code, want, w.Body)
		}
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("POST", "/v1/swaps", strings.NewReader(`{"direction":"xmr2eth","session":"`+strings.Repeat("a", 32)+`"}`)))
	if w.Code != 422 || !strings.Contains(w.Body.String(), "does not buy XMR") {
		t.Fatalf("reverse swap without a reverse offer: %d %s", w.Code, w.Body)
	}
}

func TestOpenQuotesIgnoreReverseRecords(t *testing.T) {
	eng := revEngine(t)
	m := &Maker{Engine: eng, Service: Service{MaxOpenQuotes: 1}}
	// TNegotiated and MNegotiated are the same string; reverse records must not count.
	if err := eng.Add(&swap.Record{ID: strings.Repeat("a", 32), Role: swap.Taker, Phase: swap.TNegotiated, Direction: swap.DirXmr2Eth}); err != nil {
		t.Fatal(err)
	}
	if err := m.checkOpenQuotes(); err != nil {
		t.Fatalf("reverse record counted as an open quote: %v", err)
	}
}

func signHex(k ed25519.PrivateKey, b []byte) string { return hex.EncodeToString(ed25519.Sign(k, b)) }

func TestReverseOfferCheck(t *testing.T) {
	good := ReverseOffer{PicoPerUnit: big.NewInt(1), Min: big.NewInt(1), Max: big.NewInt(2)}
	if err := good.Check(eth.Address{}, false); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]ReverseOffer{
		"no max":          {PicoPerUnit: big.NewInt(1), Min: big.NewInt(1)},
		"min > max":       {PicoPerUnit: big.NewInt(1), Min: big.NewInt(3), Max: big.NewInt(2)},
		"short lock-by":   {PicoPerUnit: big.NewInt(1), Min: big.NewInt(1), Max: big.NewInt(2), XmrLockBy: 600},
		"no static rate":  {Min: big.NewInt(1), Max: big.NewInt(2)},
		"spread too high": {PicoPerUnit: big.NewInt(1), Min: big.NewInt(1), Max: big.NewInt(2), SpreadBps: 10000},
	} {
		if o.Check(eth.Address{}, false) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if good.Check(eth.Address{9}, false) == nil {
		t.Error("token offer without oracle or gasPico accepted")
	}
	if err := good.Check(eth.Address{9}, true); err != nil {
		t.Errorf("token offer with oracle: %v", err)
	}
}
