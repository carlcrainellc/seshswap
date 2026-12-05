package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestMarkOpenSwaps(t *testing.T) {
	p := filepath.Join(t.TempDir(), openSwapsFile)
	var n atomic.Int32
	n.Store(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go markOpenSwaps(ctx, p, func() int { return int(n.Load()) }, 10*time.Millisecond)
	wait := func(want bool) {
		for i := 0; i < 200; i++ {
			_, err := os.Stat(p)
			if (err == nil) == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("file exists=%v never happened", want)
	}
	wait(true)
	n.Store(0)
	wait(false)
}
