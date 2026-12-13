package feed

import (
	"errors"
	"fmt"
	"math/big"
	"time"
)

// DefaultMaxAge is how old an ETH/USD reading may be before it is treated as
// stale: Chainlink's ETH/USD heartbeat (24 h) plus an hour. Within the
// heartbeat a feed updates whenever the price moves past its deviation
// threshold, so an older reading means the price has not moved much.
const DefaultMaxAge = 25 * time.Hour

// Fresh checks that l was updated within maxAge of now (0 = DefaultMaxAge)
// and not in the future.
func (l Latest) Fresh(maxAge time.Duration, now time.Time) error {
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	if l.Answer == nil || l.Answer.Sign() <= 0 {
		return errors.New("feed has no price")
	}
	if l.UpdatedAt.After(now.Add(5 * time.Minute)) {
		return errors.New("feed update time is in the future")
	}
	if age := now.Sub(l.UpdatedAt); age > maxAge {
		return fmt.Errorf("ETH/USD feed is stale (last update %s ago)", age.Round(time.Minute))
	}
	return nil
}

// UsdBpsToWei is bps/10000 of amount, given in base units of a USD
// stablecoin with dec decimals, converted to wei at the ETH/USD reading l
// (rounded down).
func UsdBpsToWei(l Latest, amount *big.Int, dec int, bps uint64) (*big.Int, error) {
	if l.Answer == nil || l.Answer.Sign() <= 0 || l.Decimals > 36 {
		return nil, errors.New("feed has no price")
	}
	if amount == nil || amount.Sign() < 0 || dec < 0 || dec > 18 {
		return nil, errors.New("bad amount")
	}
	pow := func(n int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }
	num := new(big.Int).Mul(amount, new(big.Int).SetUint64(bps))
	num.Mul(num, pow(18-dec))
	num.Mul(num, pow(int(l.Decimals)))
	den := new(big.Int).Mul(big.NewInt(10000), l.Answer)
	return num.Div(num, den), nil
}
