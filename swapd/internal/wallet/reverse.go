package wallet

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/api"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

// reverseQuote answers GET /v1/quote?direction=xmr2eth: the XMR to lock to
// receive val of the asset from the configured maker.
func (s *Server) reverseQuote(w http.ResponseWriter, r *http.Request, val *big.Int, wantUSDC bool, makerURL string, want uint64) {
	if s.Cfg.Demo && makerURL == "" {
		writeErr(w, 422, "selling XMR is not available in the demo")
		return
	}
	if makerURL == "" {
		writeErr(w, 400, "selling XMR needs a maker that buys XMR; set one in Settings")
		return
	}
	ctx, cancel := context.WithTimeout(withUserInitiated(r.Context()), 60*time.Second)
	defer cancel()
	base := strings.TrimRight(makerURL, "/")
	var offer api.Offer
	if err := getJSON(ctx, s.http, base+"/v1/offer", &offer); err != nil {
		writeErr(w, 502, "could not reach the maker: "+friendlyNetErr(err))
		return
	}
	if offer.Reverse == nil {
		writeErr(w, 422, "this maker does not buy XMR")
		return
	}
	if wantUSDC != !offer.Asset.IsZero() {
		if offer.Asset.IsZero() {
			writeErr(w, 422, "this maker pays in ETH, not USDC")
		} else {
			writeErr(w, 422, "this maker pays in USDC, not ETH")
		}
		return
	}
	t, err := api.GetReverseQuote(ctx, s.http, base, val, want)
	if err != nil {
		writeErr(w, 502, "could not get a quote: "+friendlyNetErr(err))
		return
	}
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	if eng != nil {
		p := api.ReverseParams{MinConfs: want}
		if err := api.CheckReverseTerms(eng, p, t.XMR, t.D1, t.D2, t.MinConfs, t.Grace, t.XmrLockBy); err != nil {
			writeErr(w, 422, "this maker's terms are outside our limits: "+err.Error())
			return
		}
	}
	writeJSON(w, 200, reverseQuoteOut(t, offer.Asset.IsZero(), base, s.Cfg.USDCDecimals))
}

func reverseQuoteOut(t *api.ReverseTerms, isEth bool, makerURL string, usdcDec int) map[string]any {
	out := map[string]any{
		"direction": swap.DirXmr2Eth,
		"value":     t.Value.String(),
		"xmr":       picoToXMR(t.XMR), "xmrPico": t.XMR,
		"gasXmr": picoToXMR(t.GasPico),
		"d1":     t.D1, "d2": t.D2, "grace": t.Grace, "minConfs": t.MinConfs,
		"expires":     t.Expires,
		"xmrLockBy":   t.XmrLockBy,
		"estLockSecs": t.EstLockSecs, "estReadySecs": t.EstReadySecs, "estDoneSecs": t.EstDoneSecs,
		"makerUrl": makerURL,
	}
	dec := 18
	if isEth {
		out["asset"], out["valueEth"], out["valueLabel"] = "ETH", weiToETH(t.Value), weiToETH(t.Value)+" ETH"
	} else {
		dec = 6
		if usdcDec > 0 {
			dec = usdcDec
		}
		out["asset"], out["valueUsdc"], out["valueLabel"] = "USDC", formatUnits(t.Value, dec), formatUnits(t.Value, dec)+" USDC"
	}
	if t.Value.Sign() > 0 {
		// XMR per one whole unit of the asset, including the maker's gas
		per := new(big.Float).Quo(new(big.Float).SetUint64(t.XMR), new(big.Float).SetInt(t.Value))
		per.Mul(per, new(big.Float).SetFloat64(pow10f(dec)/1e12))
		f, _ := per.Float64()
		out["rate"] = fmt.Sprintf("1 %s = %.6f XMR (gas included)", out["asset"], f)
	}
	return out
}

func pow10f(n int) float64 {
	f := 1.0
	for i := 0; i < n; i++ {
		f *= 10
	}
	return f
}

// startReverse starts an xmr2eth swap with the configured maker. The claim
// pays this wallet's ETH address.
func (s *Server) startReverse(ctx context.Context, w http.ResponseWriter, eng *swap.Engine, makerURL string, val *big.Int, maxXMR uint64) {
	if makerURL == "" {
		writeErr(w, 400, "no maker is configured")
		return
	}
	if maxXMR == 0 {
		writeErr(w, 400, "get a quote first")
		return
	}
	if eng.EthKey == nil {
		writeErr(w, 503, "no ETH address to receive the payment")
		return
	}
	p := api.ReverseParams{MakerURL: strings.TrimRight(makerURL, "/"), Value: val, MaxXMR: maxXMR,
		PayoutTo: eng.EthKey.Address(), MinConfs: s.wantConfs(), HTTP: s.http}
	rec, err := api.TakeReverse(ctx, eng, p)
	if err != nil {
		writeErr(w, 422, friendlyNetErr(err))
		return
	}
	go eng.StepAll(context.Background())
	writeJSON(w, 200, s.view(*rec))
}

// reverseStatus is plainStatus for an xmr2eth swap (we sell XMR; we are the
// contract's claimer).
func reverseStatus(r swap.Record, now time.Time) (status, refund string, refundAt, backAt int64) {
	a := assetWord(r)
	var t1 uint64
	if r.Swap != nil {
		t1 = r.Swap.T1
	}
	backLine := "If the maker cancels or does not finish, it refunds and your XMR comes back to your wallet."
	switch r.Phase {
	case swap.MNegotiated:
		return fmt.Sprintf("Waiting for the maker to lock its %s.", a), "None of your XMR has been sent yet.", 0, 0
	case swap.MEthLocked:
		return fmt.Sprintf("The maker locked its %s. Sending your XMR now.", a), "None of your XMR has been sent yet.", 0, 0
	case swap.MXmrLocking:
		return "Sending your XMR to the shared address.", backLine, 0, 0
	case swap.MXmrLocked:
		if r.GasWaiting {
			return gasWaitStatus(r, backLine, 0)
		}
		st := fmt.Sprintf("Your XMR is locked. Waiting for %d Monero confirmations, then the payment is claimed.", r.MinConfs)
		if t1 != 0 {
			refund = fmt.Sprintf("If the maker stops answering, we claim on our own from %s. ", formatCT(int64(t1)))
		}
		return st, refund + backLine, int64(t1), 0
	case swap.MIntent, swap.MClaiming:
		if r.GasWaiting {
			// the last chain time the claim is still signed: the intent
			// deadline less the safety margin, saved by the engine
			by := int64(r.ClaimSignBy)
			return gasWaitStatus(r, backLine, by)
		}
		return fmt.Sprintf("Claiming your %s.", a), "", 0, 0
	case swap.MWaitRefund:
		return "Waiting for the maker's refund. Your XMR then comes back to your wallet.", "", 0, 0
	case swap.MClaimed:
		return fmt.Sprintf("Done. The %s was paid to your wallet.", a), "", 0, 0
	case swap.PSweeping:
		return "The maker refunded. Moving your XMR back to your wallet.", "", 0, 0
	case swap.PDone:
		return "Your XMR is back in your wallet.", "", 0, 0
	case swap.MAborted:
		return "Stopped before any of your XMR was sent.", "", 0, 0
	case swap.PFailed:
		return "This swap needs attention. See the technical log.", "", 0, 0
	}
	return string(r.Phase), "", 0, 0
}

// gasWaitStatus is the status while the claimer address lacks the ETH to pay
// for the claim. by, when set, is the time the claim must go out before the
// maker can refund.
func gasWaitStatus(r swap.Record, backLine string, by int64) (status, refund string, refundAt, backAt int64) {
	refund = "If it does not arrive, you can send a little ETH to " + r.Claimer.Hex() + " yourself. "
	if by != 0 {
		refund += fmt.Sprintf("The claim has to go out by %s; after that the maker can refund. ", formatCT(by))
	}
	return "Your XMR is locked. Waiting for the maker's gas payment to your claim address.", refund + backLine, 0, 0
}
