//go:build seshswap_setup

package main

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// Rusty's service runs only while SeshSwap is open: SeshSwap starts it when it opens and stops it
// when it quits. So the service must start on demand (never at boot) and must not restart itself
// after a failure. Version 0.1.9 set it to delayed automatic start with restart actions; setup
// resets that on an upgrade.

// configureOnDemand sets the service to manual (demand) start and clears its failure actions. It
// changes only those settings. It is safe to run on a service that is already set that way.
func configureOnDemand(m *mgr.Mgr) error {
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	c, err := s.Config()
	if err != nil {
		return fmt.Errorf("reading the service settings: %w", err)
	}
	if c.StartType != mgr.StartManual || c.DelayedAutoStart {
		c.StartType = mgr.StartManual
		c.DelayedAutoStart = false
		if err := s.UpdateConfig(c); err != nil {
			return fmt.Errorf("setting manual start: %w", err)
		}
	}
	if err := clearFailureActions(s.Handle); err != nil {
		return fmt.Errorf("clearing recovery actions: %w", err)
	}
	// Also stop treating a nonzero exit code as a failure.
	if err := s.SetRecoveryActionsOnNonCrashFailures(false); err != nil {
		return fmt.Errorf("clearing recovery for error exits: %w", err)
	}
	return nil
}

// clearFailureActions removes the service's recovery actions, like "sc failure <name> reset= 0
// actions= ”". Windows deletes the list when the action count is zero and the pointer isn't nil.
func clearFailureActions(h windows.Handle) error {
	var none [1]windows.SC_ACTION
	fa := windows.SERVICE_FAILURE_ACTIONS{ActionsCount: 0, Actions: &none[0], ResetPeriod: 0}
	return windows.ChangeServiceConfig2(h, windows.SERVICE_CONFIG_FAILURE_ACTIONS, (*byte)(unsafe.Pointer(&fa)))
}
