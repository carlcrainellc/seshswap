package api

import (
	"math/big"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/store"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

func TestCheckOpenQuotes(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "s"), "test")
	if err != nil {
		t.Fatal(err)
	}
	eng := &swap.Engine{Role: swap.Maker, Store: st, Policy: swap.DefaultPolicy()}
	if err := eng.Load(); err != nil {
		t.Fatal(err)
	}
	m := &Maker{Engine: eng, Service: Service{MaxOpenQuotes: 2}}
	if err := m.checkOpenQuotes(); err != nil {
		t.Fatalf("empty: %v", err)
	}
	for _, id := range []string{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	} {
		if err := eng.Add(&swap.Record{ID: id, Role: swap.Maker, Phase: swap.MNegotiated, Value: big.NewInt(1), Asset: eth.Address{}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.checkOpenQuotes(); err == nil {
		t.Fatal("expected open-quote limit")
	}
	// 0 is the small default cap, not "no limit".
	m.MaxOpenQuotes = 0
	if err := m.checkOpenQuotes(); err != nil {
		t.Fatalf("2 open under the default cap: %v", err)
	}
	for i := 2; i < DefaultMaxOpenQuotes; i++ {
		id := strings.Repeat(string(rune('c'+i)), 32)
		if err := eng.Add(&swap.Record{ID: id, Role: swap.Maker, Phase: swap.MNegotiated, Value: big.NewInt(1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.checkOpenQuotes(); err == nil {
		t.Fatal("default cap not applied")
	}
}

func TestExposureCapDefaultsFromOffer(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "s"), "test")
	if err != nil {
		t.Fatal(err)
	}
	eng := &swap.Engine{Role: swap.Maker, Store: st, Policy: swap.DefaultPolicy()}
	_ = eng.Load()
	ppu := big.NewInt(30e12)                                      // 30 XMR per ETH
	m := &Maker{Engine: eng, Offer: Offer{Max: big.NewInt(1e17)}} // 0.1 ETH = 3 XMR
	if got := m.exposureLimit(ppu); got != 12e12 {
		t.Fatalf("default exposure %d, want 4 x 3 XMR", got)
	}
	if err := m.checkExposure(3e12, ppu); err != nil {
		t.Fatal(err)
	}
	if err := eng.Add(&swap.Record{ID: strings.Repeat("a", 32), Role: swap.Maker, Phase: swap.MNegotiated, XMR: 10e12}); err != nil {
		t.Fatal(err)
	}
	if err := m.checkExposure(3e12, ppu); err == nil {
		t.Fatal("exposure over the default cap accepted")
	}
	m.MaxExposure = 20e12
	if err := m.checkExposure(3e12, ppu); err != nil {
		t.Fatalf("configured cap: %v", err)
	}
}
