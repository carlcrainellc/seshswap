package wallet

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

func TestReverseViewHidesSecretsAndSaysWhatHappens(t *testing.T) {
	ck, _ := eth.NewKey()
	r := swap.Record{ID: strings.Repeat("a", 32), Role: swap.Maker, Direction: swap.DirXmr2Eth, Phase: swap.MXmrLocked,
		Value: big.NewInt(5e17), XMR: 1e12, MinConfs: 10, D1: 5000, XmrLockBy: 1500,
		MySpend: "0102", ClaimerKey: ck.Hex(), Claimer: ck.Address(), Swap: &eth.Swap{T1: 2_000_000_000, T2: 2_000_003_600}}
	v := PublicView(r, time.Now())
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), ck.Hex()) || strings.Contains(string(b), "0102") {
		t.Fatal("view leaks key material")
	}
	if v.Direction != swap.DirXmr2Eth || v.Claimer != ck.Address().Hex() || v.XmrLockByUnix != 2_000_000_000-5000+1500 {
		t.Fatalf("view %+v", v)
	}
	if !strings.Contains(v.Status, "10 Monero confirmations") || !strings.Contains(v.RefundLine, "XMR comes back") {
		t.Fatalf("status %q / %q", v.Status, v.RefundLine)
	}
	r.GasWaiting = true
	if v := PublicView(r, time.Now()); !strings.Contains(v.Status, "gas") || !strings.Contains(v.RefundLine, ck.Address().Hex()) {
		t.Fatalf("gas wait status %q / %q", v.Status, v.RefundLine)
	}
	// after the intent the same top-up text shows, with the deadline
	r.Phase, r.IntentAt, r.Swap.Grace = swap.MIntent, 2_000_000_000, 7200
	r.ClaimSignBy = 2_000_007_200 - 3600 // intent deadline less the Arbitrum margin
	for _, ph := range []swap.Phase{swap.MIntent, swap.MClaiming} {
		r.Phase = ph
		v := PublicView(r, time.Now())
		if !strings.Contains(v.Status, "gas payment") || !strings.Contains(v.RefundLine, ck.Address().Hex()) ||
			!strings.Contains(v.RefundLine, "The claim will not be signed after "+formatCT(2_000_003_600)) ||
			strings.Contains(v.RefundLine, formatCT(2_000_007_200)) || strings.Contains(v.RefundLine, "maker can refund") {
			t.Fatalf("%s: gas wait status %q / %q", ph, v.Status, v.RefundLine)
		}
	}
	// before the intent deadline is known, no deadline is shown
	r.ClaimSignBy = 0
	if v := PublicView(r, time.Now()); strings.Contains(v.RefundLine, "will not be signed") || !strings.Contains(v.RefundLine, ck.Address().Hex()) {
		t.Fatalf("unknown deadline: %q", v.RefundLine)
	}
	r.GasWaiting = false
	if s, _, _, _ := plainStatus(r, time.Now()); !strings.HasPrefix(s, "Claiming") {
		t.Fatalf("claiming status %q", s)
	}
	for _, ph := range []swap.Phase{swap.MNegotiated, swap.MEthLocked, swap.MXmrLocking, swap.MIntent, swap.MClaiming,
		swap.MWaitRefund, swap.MClaimed, swap.PSweeping, swap.PDone, swap.MAborted, swap.PFailed} {
		r.Phase = ph
		if s, _, _, _ := plainStatus(r, time.Now()); s == "" || s == string(ph) {
			t.Errorf("no plain status for %s", ph)
		}
	}
}
