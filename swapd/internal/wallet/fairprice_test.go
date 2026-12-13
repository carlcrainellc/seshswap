package wallet

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/chaincfg"
	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
)

// The built-in Arbitrum Sepolia XMR/USD feed is a mock: the fair-price check
// must report itself off and make no RPC call or comparison.
func TestFairPriceOffForMockFeed(t *testing.T) {
	ch, ok := chaincfg.Lookup("arbitrum-sepolia")
	if !ok {
		t.Fatal("no arbitrum-sepolia chain")
	}
	if !chaincfg.MockXMRUSDFeed(strings.ToLower(ch.XMRUSDFeed)) {
		t.Fatal("arbitrum-sepolia XMR/USD feed not marked as a mock")
	}
	s, _ := newTestServer(t)
	addr, err := eth.ParseAddress(ch.XMRUSDFeed)
	if err != nil {
		t.Fatal(err)
	}
	s.Cfg.XMRUSDFeed, s.Cfg.ChainLabel = addr, "Arbitrum Sepolia"
	s.eth = eth.NewClient("http://127.0.0.1:1") // unreachable: any call would fail
	chk, err := s.fairPrice(context.Background(), "", big.NewInt(1e15), 1e12)
	if err != nil {
		t.Fatal(err)
	}
	if chk == nil || !chk.Off || chk.Warn || chk.OffBps != 0 || !strings.Contains(chk.Source, "Arbitrum Sepolia") {
		t.Fatalf("check = %+v", chk)
	}
}

func TestMockFeedOnlyBuiltinMocks(t *testing.T) {
	if chaincfg.MockXMRUSDFeed("0x0000000000000000000000000000000000000001") || chaincfg.MockXMRUSDFeed("") {
		t.Fatal("non-mock address reported as mock")
	}
}
