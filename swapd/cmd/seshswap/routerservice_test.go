package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeSvc struct {
	st         svcState
	calls      []string
	stopTakes  int // State() calls spent stopping
	startTakes int
	n          int
	failStop   bool
	failStart  bool
	stuck      bool
	diesAfter  int // Running -> Stopped after this many Running reads (0 = never)
	runs       int
}

func (f *fakeSvc) State() (svcState, error) {
	switch f.st {
	case svcStopPending:
		if !f.stuck {
			f.n++
			if f.n > f.stopTakes {
				f.st = svcStopped
			}
		}
	case svcStartPending:
		f.n++
		if f.n > f.startTakes {
			f.st = svcRunning
		}
	case svcRunning:
		f.runs++
		if f.diesAfter > 0 && f.runs > f.diesAfter {
			f.st = svcStopped
		}
	}
	return f.st, nil
}
func (f *fakeSvc) Stop() error {
	f.calls = append(f.calls, "stop")
	if f.failStop {
		return errors.New("access denied")
	}
	f.st, f.n = svcStopPending, 0
	return nil
}
func (f *fakeSvc) Start() error {
	f.calls = append(f.calls, "start")
	if f.failStart {
		return errors.New("access denied")
	}
	f.st, f.n, f.runs = svcStartPending, 0, 0
	return nil
}

var fast = restartTimes{stop: 300 * time.Millisecond, start: 300 * time.Millisecond, answer: 300 * time.Millisecond, poll: 5 * time.Millisecond}

func answersAfter(n int) func(context.Context, string) error {
	i := 0
	return func(context.Context, string) error {
		i++
		if i > n {
			return nil
		}
		return errors.New("refused")
	}
}

func TestEnsureRunningStartsAStoppedService(t *testing.T) {
	f := &fakeSvc{st: svcStopped, startTakes: 1}
	if err := ensureRunning(context.Background(), f, fast); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "start" {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestEnsureRunningLeavesARunningServiceAlone(t *testing.T) {
	f := &fakeSvc{st: svcRunning}
	if err := ensureRunning(context.Background(), f, fast); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestEnsureRunningWaitsForAStopInProgressBeforeStarting(t *testing.T) {
	f := &fakeSvc{st: svcStopPending, stopTakes: 2, startTakes: 1}
	if err := ensureRunning(context.Background(), f, fast); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "start" || f.st != svcRunning {
		t.Fatalf("calls %v state %v", f.calls, f.st)
	}
}

func TestEnsureRunningReportsARefusedStart(t *testing.T) {
	f := &fakeSvc{st: svcStopped, failStart: true}
	if err := ensureRunning(context.Background(), f, fast); err == nil || !strings.Contains(err.Error(), "couldn't start") {
		t.Fatalf("err %v", err)
	}
}

func TestStopServiceStopsAndWaits(t *testing.T) {
	f := &fakeSvc{st: svcRunning, stopTakes: 2}
	if err := stopService(context.Background(), f, fast); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "stop" || f.st != svcStopped {
		t.Fatalf("calls %v state %v", f.calls, f.st)
	}
	g := &fakeSvc{st: svcStopped}
	if err := stopService(context.Background(), g, fast); err != nil || len(g.calls) != 0 {
		t.Fatalf("stopped service: err %v calls %v", err, g.calls)
	}
}

func TestStopServiceReportsARefusedOrStuckStop(t *testing.T) {
	f := &fakeSvc{st: svcRunning, failStop: true}
	if err := stopService(context.Background(), f, fast); err == nil || !strings.Contains(err.Error(), "couldn't stop") {
		t.Fatalf("refused: %v", err)
	}
	g := &fakeSvc{st: svcRunning, stuck: true}
	if err := stopService(context.Background(), g, fast); err == nil || !strings.Contains(err.Error(), "didn't stop") {
		t.Fatalf("stuck: %v", err)
	}
}

func TestRestartStopsThenStartsThenWaitsForTheRouter(t *testing.T) {
	f := &fakeSvc{st: svcRunning, stopTakes: 2, startTakes: 1}
	if err := restartService(context.Background(), f, "tcp://127.0.0.1:1190", fast, answersAfter(3)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "stop,start" {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestRestartOfAStoppedServiceJustStartsIt(t *testing.T) {
	f := &fakeSvc{st: svcStopped}
	if err := restartService(context.Background(), f, "127.0.0.1:1190", fast, answersAfter(0)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "start" {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestNeverStartsWhileTheOldOneIsStillStopping(t *testing.T) {
	f := &fakeSvc{st: svcRunning, stuck: true}
	err := restartService(context.Background(), f, "127.0.0.1:1190", fast, answersAfter(0))
	if err == nil || !strings.Contains(err.Error(), "didn't stop") {
		t.Fatalf("err %v", err)
	}
	if strings.Join(f.calls, ",") != "stop" {
		t.Fatalf("started too early: %v", f.calls)
	}
}

func TestRefusedStopOrStartIsReported(t *testing.T) {
	f := &fakeSvc{st: svcRunning, failStop: true}
	if err := restartService(context.Background(), f, "", fast, answersAfter(0)); err == nil || !strings.Contains(err.Error(), "couldn't stop") {
		t.Fatalf("stop: %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("nothing may start after a refused stop: %v", f.calls)
	}
	g := &fakeSvc{st: svcStopped, failStart: true}
	if err := restartService(context.Background(), g, "", fast, answersAfter(0)); err == nil || !strings.Contains(err.Error(), "couldn't start") {
		t.Fatalf("start: %v", err)
	}
}

func TestRouterThatNeverAnswersTimesOut(t *testing.T) {
	f := &fakeSvc{st: svcStopped}
	err := restartService(context.Background(), f, "127.0.0.1:1190", fast, answersAfter(1<<30))
	if err == nil || !strings.Contains(err.Error(), "didn't answer") {
		t.Fatalf("err %v", err)
	}
}

func TestServiceThatStopsAgainIsNotWaitedOut(t *testing.T) {
	f := &fakeSvc{st: svcStopped, diesAfter: 1}
	slow := fast
	slow.answer = 5 * time.Second
	start := time.Now()
	err := restartService(context.Background(), f, "127.0.0.1:1190", slow, answersAfter(1<<30))
	if err == nil || !strings.Contains(err.Error(), "stopped again") {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("waited out the clock")
	}
}

func TestCancelledContextStops(t *testing.T) {
	f := &fakeSvc{st: svcRunning, stuck: true}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	long := fast
	long.stop = 10 * time.Second
	if err := restartService(ctx, f, "", long, answersAfter(0)); err == nil {
		t.Fatal("no error")
	}
}

func TestRPCHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"tcp://127.0.0.1:1190": "127.0.0.1:1190", "127.0.0.1:1190": "127.0.0.1:1190", "": "", "ipc:///tmp/x": "", "garbage": "",
	} {
		if got := rpcHostPort(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
