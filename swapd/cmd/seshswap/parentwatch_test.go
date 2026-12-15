package main

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestParentAfterOpenFailed(t *testing.T) {
	cases := []struct {
		isSeshSwap, gone bool
		want             parentState
	}{
		{true, false, parentAlive},    // still running, open refused
		{true, true, parentAlive},     // still a SeshSwap: never "ended"
		{false, true, parentEnded},    // no such process
		{false, false, parentUnknown}, // can't tell
	}
	for _, c := range cases {
		if got := parentAfterOpenFailed(c.isSeshSwap, c.gone); got != c.want {
			t.Errorf("isSeshSwap=%v gone=%v: got %v want %v", c.isSeshSwap, c.gone, got, c.want)
		}
	}
}

func TestWaitParentEndDoesNotGiveUpWhileUnknown(t *testing.T) {
	var calls, notes int32
	done := make(chan struct{})
	go func() {
		waitParentEnd(42,
			func(int) (bool, bool) {
				n := atomic.AddInt32(&calls, 1)
				if n < 4 {
					return false, false // open failed, reason unknown
				}
				return false, true // gone
			},
			func(int) bool { return atomic.LoadInt32(&calls) < 3 },
			time.Millisecond,
			func() { atomic.AddInt32(&notes, 1) })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("did not return after the parent was gone")
	}
	if atomic.LoadInt32(&calls) != 4 {
		t.Fatalf("calls %d, want 4", calls)
	}
	if atomic.LoadInt32(&notes) != 1 {
		t.Fatalf("notes %d, want 1", notes)
	}
}

func TestWaitParentEndReturnsWhenTheWaitSucceeds(t *testing.T) {
	waitParentEnd(1, func(int) (bool, bool) { return true, false }, func(int) bool { return true }, time.Millisecond, nil)
}
