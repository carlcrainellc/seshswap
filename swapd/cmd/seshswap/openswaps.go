package main

import (
	"context"
	"os"
	"strconv"
	"time"
)

// openSwapsFile in the data directory holds the number of unfinished swaps while the
// wallet runs unlocked with at least one. SeshSwap-setup reads it to ask before it
// closes the wallet for an update (an open swap can't take its next step while the
// wallet is closed).
const openSwapsFile = "open-swaps"

func markOpenSwaps(ctx context.Context, path string, count func() int, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	last := -1
	for {
		n := count()
		if n != last {
			if n > 0 {
				_ = os.WriteFile(path, []byte(strconv.Itoa(n)+"\n"), 0o600)
			} else {
				_ = os.Remove(path)
			}
			last = n
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
