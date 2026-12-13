package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func runSupervise(t *testing.T, open func() int, bgOK bool) (req chan bool, done <-chan struct{}, bgCalls *int32) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req = make(chan bool, 4)
	bgCalls = new(int32)
	go superviseQuit(ctx, cancel, req, open, func(int) bool { atomic.AddInt32(bgCalls, 1); return bgOK }, 5*time.Millisecond)
	return req, ctx.Done(), bgCalls
}

func waitDone(t *testing.T, done <-chan struct{}, want bool) {
	t.Helper()
	select {
	case <-done:
		if !want {
			t.Fatal("quit although a swap is open")
		}
	case <-time.After(300 * time.Millisecond):
		if want {
			t.Fatal("did not quit")
		}
	}
}

func TestQuitWithNoOpenSwapEndsAtOnce(t *testing.T) {
	req, done, bg := runSupervise(t, func() int { return 0 }, true)
	req <- false
	waitDone(t, done, true)
	if atomic.LoadInt32(bg) != 0 {
		t.Fatal("went to the background with nothing open")
	}
}

func TestQuitWithOpenSwapStaysUntilItFinishes(t *testing.T) {
	var open int32 = 2
	req, done, bg := runSupervise(t, func() int { return int(atomic.LoadInt32(&open)) }, true)
	req <- false
	waitDone(t, done, false)
	req <- false // a second quit request while finishing changes nothing
	waitDone(t, done, false)
	atomic.StoreInt32(&open, 1)
	waitDone(t, done, false)
	atomic.StoreInt32(&open, 0)
	waitDone(t, done, true)
	if atomic.LoadInt32(bg) != 1 {
		t.Fatalf("background entered %d times", atomic.LoadInt32(bg))
	}
}

func TestQuitWithABusyWalletKeepsTheSwap(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req := make(chan bool, 1)
	var bgCalls int32
	go superviseQuit(ctx, cancel, req, func() int { <-block; return 0 }, func(int) bool { atomic.AddInt32(&bgCalls, 1); return true }, 5*time.Millisecond)
	req <- false
	select {
	case <-ctx.Done():
		t.Fatal("quit while the open-swap count was unknown")
	case <-time.After(2500 * time.Millisecond):
	}
	if atomic.LoadInt32(&bgCalls) != 1 {
		t.Fatalf("background entered %d times", bgCalls)
	}
}

func TestQuitNowEndsEvenWithAnOpenSwap(t *testing.T) {
	var open int32 = 1
	req, done, _ := runSupervise(t, func() int { return int(atomic.LoadInt32(&open)) }, true)
	req <- false
	waitDone(t, done, false)
	req <- true
	waitDone(t, done, true)
}

func TestQuitWithOpenSwapEndsWhereThereIsNoBackgroundMode(t *testing.T) {
	req, done, _ := runSupervise(t, func() int { return 1 }, false)
	req <- false
	waitDone(t, done, true)
}
