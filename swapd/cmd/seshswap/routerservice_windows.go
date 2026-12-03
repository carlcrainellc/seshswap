package main

import (
	"context"
	"fmt"

	"golang.org/x/sys/windows"
)

// rustyService restarts Rusty's RustySessionRouter service through the Windows service manager.
// It asks for exactly start, stop and query on that one service: what setup lets the account
// that installed Rusty do (other accounts on the PC get nothing). It cannot (and does not try to) change the service's settings.
type rustyService struct{}

const rustySvcName = "RustySessionRouter"

const svcRights = windows.SERVICE_START | windows.SERVICE_STOP | windows.SERVICE_QUERY_STATUS

func openRusty(access uint32) (windows.Handle, windows.Handle, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return 0, 0, err
	}
	name, _ := windows.UTF16PtrFromString(rustySvcName)
	h, err := windows.OpenService(m, name, access)
	if err != nil {
		windows.CloseServiceHandle(m)
		return 0, 0, err
	}
	return m, h, nil
}

// Installed: the service exists. An account that may not even query it still sees it exists
// (the service manager says "access denied", not "no such service").
func (rustyService) Installed() bool {
	m, h, err := openRusty(windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return err == windows.ERROR_ACCESS_DENIED
	}
	windows.CloseServiceHandle(h)
	windows.CloseServiceHandle(m)
	return true
}

// Allowed: this account may start, stop and query it.
func (rustyService) Allowed() bool {
	m, h, err := openRusty(svcRights)
	if err != nil {
		return false
	}
	windows.CloseServiceHandle(h)
	windows.CloseServiceHandle(m)
	return true
}

// Stopped: the service is installed and stopped. Any error (including access denied) is "not known
// to be stopped", so the open-swap rule still applies.
func (rustyService) Stopped() bool {
	m, h, err := openRusty(windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(m)
	defer windows.CloseServiceHandle(h)
	st, err := scmCtl{h}.State()
	return err == nil && st == svcStopped
}

type scmCtl struct{ h windows.Handle }

func (c scmCtl) State() (svcState, error) {
	var st windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(c.h, &st); err != nil {
		return svcOther, err
	}
	switch st.CurrentState {
	case windows.SERVICE_STOPPED:
		return svcStopped, nil
	case windows.SERVICE_STOP_PENDING:
		return svcStopPending, nil
	case windows.SERVICE_START_PENDING:
		return svcStartPending, nil
	case windows.SERVICE_RUNNING:
		return svcRunning, nil
	}
	return svcOther, nil
}

func (c scmCtl) Stop() error {
	var st windows.SERVICE_STATUS
	return windows.ControlService(c.h, windows.SERVICE_CONTROL_STOP, &st)
}

func (c scmCtl) Start() error { return windows.StartService(c.h, 0, nil) }

func (rustyService) Restart(ctx context.Context, rpc string) error {
	m, h, err := openRusty(svcRights)
	if err != nil {
		if errno, ok := err.(windows.Errno); ok && errno == windows.ERROR_ACCESS_DENIED {
			return fmt.Errorf("this Windows account isn't allowed to restart it: only the account that installed it and administrators may. Restart it from an administrator window, or have an administrator allow this account (see C:\\Rusty\\README.txt)")
		}
		return err
	}
	defer windows.CloseServiceHandle(m)
	defer windows.CloseServiceHandle(h)
	return restartService(ctx, scmCtl{h}, rpc, defaultRestartTimes, tcpDial)
}
