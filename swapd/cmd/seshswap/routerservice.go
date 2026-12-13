package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// The logic behind the wallet's "Restart router" button for Rusty's Windows service. It runs
// against a small interface so it is tested on any OS; routerservice_windows.go talks to the
// Windows service manager with only the three rights the installing user is given (start, stop,
// query), which is what rusty-setup grants.

type svcState int

const (
	svcStopped svcState = iota
	svcStopPending
	svcStartPending
	svcRunning
	svcOther
)

type svcCtl interface {
	State() (svcState, error)
	Stop() error  // ask; don't wait
	Start() error // ask; don't wait
}

type restartTimes struct {
	stop, start, answer time.Duration
	poll                time.Duration
}

var defaultRestartTimes = restartTimes{stop: 60 * time.Second, start: 30 * time.Second, answer: 60 * time.Second, poll: 500 * time.Millisecond}

// restartService stops the service if it is running, starts it, and waits until the router
// listens on rpc. It never starts while the old process may still be going.
func restartService(ctx context.Context, c svcCtl, rpc string, t restartTimes, dial func(ctx context.Context, addr string) error) error {
	st, err := c.State()
	if err != nil {
		return err
	}
	if st != svcStopped {
		if st != svcStopPending {
			if err := c.Stop(); err != nil {
				if st2, e2 := c.State(); e2 != nil || (st2 != svcStopped && st2 != svcStopPending) {
					return fmt.Errorf("couldn't stop it: %w", err)
				}
			}
		}
		if err := waitState(ctx, c, svcStopped, t.stop, t.poll); err != nil {
			return fmt.Errorf("it didn't stop in %d s", int(t.stop.Seconds()))
		}
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("couldn't start it: %w", err)
	}
	if err := waitState(ctx, c, svcRunning, t.start, t.poll); err != nil {
		return fmt.Errorf("it didn't start in %d s", int(t.start.Seconds()))
	}
	addr := rpcHostPort(rpc)
	if addr == "" {
		return nil // nothing to wait on
	}
	deadline := time.Now().Add(t.answer)
	for {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := dial(dctx, addr)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("it started but didn't answer in %d s", int(t.answer.Seconds()))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(t.poll):
		}
		if st, e := c.State(); e == nil && st == svcStopped {
			return errors.New("it stopped again while starting; see rusty-service.log in the Rusty folder")
		}
	}
}

// ensureRunning starts the service unless it is already running (or starting), and waits
// until it reports running. It waits out a stop in progress first.
func ensureRunning(ctx context.Context, c svcCtl, t restartTimes) error {
	st, err := c.State()
	if err != nil {
		return err
	}
	switch st {
	case svcRunning:
		return nil
	case svcStartPending:
		return waitState(ctx, c, svcRunning, t.start, t.poll)
	case svcStopPending:
		if err := waitState(ctx, c, svcStopped, t.stop, t.poll); err != nil {
			return fmt.Errorf("it didn't stop in %d s", int(t.stop.Seconds()))
		}
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("couldn't start it: %w", err)
	}
	if err := waitState(ctx, c, svcRunning, t.start, t.poll); err != nil {
		return fmt.Errorf("it didn't start in %d s", int(t.start.Seconds()))
	}
	return nil
}

// stopService stops the service if it is running and waits until it has stopped.
func stopService(ctx context.Context, c svcCtl, t restartTimes) error {
	st, err := c.State()
	if err != nil {
		return err
	}
	if st == svcStopped {
		return nil
	}
	if st != svcStopPending {
		if err := c.Stop(); err != nil {
			if st2, e2 := c.State(); e2 != nil || (st2 != svcStopped && st2 != svcStopPending) {
				return fmt.Errorf("couldn't stop it: %w", err)
			}
		}
	}
	if err := waitState(ctx, c, svcStopped, t.stop, t.poll); err != nil {
		return fmt.Errorf("it didn't stop in %d s", int(t.stop.Seconds()))
	}
	return nil
}

func waitState(ctx context.Context, c svcCtl, want svcState, limit, poll time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		if st, err := c.State(); err == nil && st == want {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("timeout")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// rpcHostPort: "tcp://127.0.0.1:1190" or "127.0.0.1:1190" -> "127.0.0.1:1190". "" for anything else.
func rpcHostPort(rpc string) string {
	r := strings.TrimPrefix(strings.TrimSpace(rpc), "tcp://")
	if strings.Contains(r, "/") {
		return ""
	}
	if _, _, err := net.SplitHostPort(r); err != nil {
		return ""
	}
	return r
}

func tcpDial(ctx context.Context, addr string) error {
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err == nil {
		c.Close()
	}
	return err
}
