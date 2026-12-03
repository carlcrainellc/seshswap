//go:build seshswap_setup

package main

import (
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc/mgr"
)

// Rusty's service is installed with a manual start, so after a reboot the router stayed
// stopped and the wallet had no private connection until someone started it by hand
// (found in the 1 Dec 2026 Windows smoke test). Setup now makes it start by itself, a
// little after boot (delayed automatic start, so it doesn't compete with the rest of
// start-up and the network is usually up), and restart if the service itself dies.
//
// The program Rusty runs inside the service already restarts the router process when it
// exits; the recovery actions below cover the service process going away.

// recoveryPlan: restart after 5 s, then 30 s, then 60 s; forget the count after a day.
var recoveryPlan = []mgr.RecoveryAction{
	{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
	{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
}

const recoveryResetSeconds = 24 * 60 * 60

// configureAutostart sets the service to start automatically (delayed) and to recover
// from failures. It changes only those settings. A failure is reported, not fatal: the
// wallet's Restart router button still starts the service by hand.
func configureAutostart(m *mgr.Mgr) error {
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	c, err := s.Config()
	if err != nil {
		return fmt.Errorf("reading the service settings: %w", err)
	}
	if c.StartType != mgr.StartAutomatic || !c.DelayedAutoStart {
		c.StartType = mgr.StartAutomatic
		c.DelayedAutoStart = true
		if err := s.UpdateConfig(c); err != nil {
			return fmt.Errorf("setting automatic start: %w", err)
		}
	}
	if err := s.SetRecoveryActions(recoveryPlan, recoveryResetSeconds); err != nil {
		return fmt.Errorf("setting recovery actions: %w", err)
	}
	// Also recover when the service stops with an error code instead of crashing.
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("setting recovery for error exits: %w", err)
	}
	return nil
}
