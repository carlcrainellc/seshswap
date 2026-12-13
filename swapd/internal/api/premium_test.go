package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

// feedNode answers latestRoundData and decimals for an 8-decimal ETH/USD feed.
func feedNode(t *testing.T, usd int64, updated time.Time) *eth.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any               `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res := "0x"
		if req.Method == "eth_call" && len(req.Params) > 0 {
			var m map[string]string
			_ = json.Unmarshal(req.Params[0], &m)
			switch m["data"] {
			case "0xfeaf968c":
				res = fmt.Sprintf("0x%064x%064x%064x%064x%064x", 1, usd*1e8, updated.Unix(), updated.Unix(), 1)
			case "0x313ce567":
				res = fmt.Sprintf("0x%064x", 8)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
	}))
	t.Cleanup(srv.Close)
	return eth.NewClient(srv.URL)
}

var usdc = eth.Address{0x91}
var feedAddr = eth.Address{0xd3}

// A USDC offer with premiumBps quotes that share of the USDC value in wei.
func TestMakerQuotesUSDCPremiumInWei(t *testing.T) {
	c := feedNode(t, 2000, time.Now().Add(-time.Minute))
	eng := &swap.Engine{K: &eth.Contract{C: c}, Policy: swap.DefaultPolicy()}
	m := &Maker{Engine: eng, Offer: Offer{Asset: usdc, PremiumBps: 50}, Service: Service{AssetDecimals: 6, ETHUSDFeed: feedAddr}}
	got, err := m.tokenPremium(context.Background(), big.NewInt(100_000_000)) // 100 USDC
	if err != nil || got.Cmp(big.NewInt(25e13)) != 0 {                       // 0.5 USD at 2000 USD/ETH
		t.Fatalf("premium %v %v", got, err)
	}
	// Stale feed: refuse to quote.
	m.Engine.K.C = feedNode(t, 2000, time.Now().Add(-30*time.Hour))
	if _, err := m.tokenPremium(context.Background(), big.NewInt(100_000_000)); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale feed: %v", err)
	}
	// No feed configured: refuse.
	m.ETHUSDFeed = eth.Address{}
	if _, err := m.tokenPremium(context.Background(), big.NewInt(100_000_000)); err == nil {
		t.Fatal("token premium without a feed")
	}
}

// The taker caps a token swap's premium (wei) at MaxPremiumBps of the USDC
// value, converted with the same feed.
func TestTakerChecksUSDCPremiumAgainstFeed(t *testing.T) {
	c := feedNode(t, 2000, time.Now().Add(-time.Minute))
	e := &swap.Engine{K: &eth.Contract{C: c}, Policy: swap.DefaultPolicy(), AssumeBlockSecs: 120}
	pol := e.Policy
	p := TakeParams{Value: big.NewInt(100_000_000), MinD1: 2*pol.Margin + 1800, MinD2: 2 * pol.Margin, MaxConfs: 60,
		MinConfs: swap.XmrConfFloor, Asset: usdc, ETHUSDFeed: feedAddr}
	check := func(premium *big.Int) error {
		_, err := CheckTerms(context.Background(), e, p, 10800, 3600, 10, 1e9, 21600, premium)
		return err
	}
	if err := check(big.NewInt(5e14)); err != nil { // exactly 1% (1 USD)
		t.Fatalf("1%% premium refused: %v", err)
	}
	var te TermsError
	if err := check(big.NewInt(6e14)); !errors.As(err, &te) {
		t.Fatalf("1.2%% premium accepted: %v", err)
	}
	if err := check(new(big.Int)); err != nil {
		t.Fatalf("zero premium: %v", err)
	}
	p.ETHUSDFeed = eth.Address{}
	if err := check(big.NewInt(1e13)); !errors.As(err, &te) {
		t.Fatalf("premium accepted with no feed to value it: %v", err)
	}
}
