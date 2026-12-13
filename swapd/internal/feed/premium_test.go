package feed

import (
	"math/big"
	"testing"
	"time"
)

func TestUsdBpsToWei(t *testing.T) {
	l := Latest{Answer: big.NewInt(2000_00000000), Decimals: 8} // 2000 USD per ETH
	// 1% of 100 USDC (6 decimals) is 1 USD = 0.0005 ETH.
	got, err := UsdBpsToWei(l, big.NewInt(100_000_000), 6, 100)
	if err != nil || got.Cmp(big.NewInt(5e14)) != 0 {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := UsdBpsToWei(Latest{Answer: big.NewInt(0), Decimals: 8}, big.NewInt(1), 6, 100); err == nil {
		t.Fatal("zero price accepted")
	}
}

func TestFresh(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := Latest{Answer: big.NewInt(1), UpdatedAt: now.Add(-time.Hour)}
	if err := l.Fresh(0, now); err != nil {
		t.Fatal(err)
	}
	l.UpdatedAt = now.Add(-26 * time.Hour)
	if err := l.Fresh(0, now); err == nil {
		t.Fatal("stale reading accepted")
	}
	l.UpdatedAt = now.Add(time.Hour)
	if err := l.Fresh(0, now); err == nil {
		t.Fatal("future reading accepted")
	}
}
