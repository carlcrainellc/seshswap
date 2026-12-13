package swap

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
)

func addStepRecord(t *testing.T, e *Engine, id string, t1 uint64) {
	t.Helper()
	r := &Record{ID: id, Role: Taker, Phase: TLocked, Swap: &eth.Swap{T1: t1, T2: t1 + 3600}}
	if err := e.Add(r); err != nil {
		t.Fatal(err)
	}
}

// A swap whose step hangs (a stuck Monero call) must not hold back the
// other swaps, within one round or across rounds of Run.
func TestStuckSwapDoesNotBlockOthers(t *testing.T) {
	now := uint64(time.Now().Unix())
	e := &Engine{Store: testStore(t), StepTimeout: 10 * time.Second}
	addStepRecord(t, e, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", now+100)
	addStepRecord(t, e, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", now+200)
	release := make(chan struct{})
	var mu sync.Mutex
	steps := map[string]int{}
	e.stepFn = func(ctx context.Context, r *Record) error {
		mu.Lock()
		steps[r.ID]++
		mu.Unlock()
		if r.ID[0] == 'a' {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx, 20*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		a, b := steps["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"], steps["bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"]
		mu.Unlock()
		if b >= 5 {
			if a != 1 {
				t.Fatalf("stuck swap stepped %d times at once", a)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("other swap stepped only %d times while one was stuck", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	cancel()
	<-done
}

// With one slot, swaps start nearest deadline first.
func TestStepAllNearestDeadlineFirst(t *testing.T) {
	now := uint64(time.Now().Unix())
	e := &Engine{Store: testStore(t), MaxParallelSteps: 1}
	addStepRecord(t, e, "cccccccccccccccccccccccccccccccc", now+3000)
	addStepRecord(t, e, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", now+1000)
	addStepRecord(t, e, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", now+2000)
	var mu sync.Mutex
	var order []byte
	e.stepFn = func(ctx context.Context, r *Record) error {
		mu.Lock()
		order = append(order, r.ID[0])
		mu.Unlock()
		return nil
	}
	e.StepAll(context.Background())
	if string(order) != "abc" {
		t.Fatalf("step order %q, want nearest deadline first", order)
	}
}
