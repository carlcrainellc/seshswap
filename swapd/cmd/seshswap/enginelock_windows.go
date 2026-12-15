package main

// One SeshSwap engine per data directory, and a record of the running engines of this Windows
// account.
//
// Two engines on the same data directory would fight over the wallet, and the second would replace
// the first one's router watcher. The engine holds an exclusive lock on engine.lock in its data
// directory for its whole life; Windows releases it when the process ends, however it ends.
//
// The router service is shared, so an engine also records its pid in the account's default data
// directory. Before the router is stopped, the record shows whether another engine (with another
// data directory) still needs it.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

var (
	engineLockMu sync.Mutex
	engineLock   *os.File
)

// lockEngine takes this data directory's engine lock. busy is true if another engine holds it.
func lockEngine(dir string) (busy bool, err error) {
	engineLockMu.Lock()
	defer engineLockMu.Unlock()
	if engineLock != nil {
		return false, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "engine.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	var ol windows.Overlapped
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	if err != nil {
		f.Close()
		if err == windows.ERROR_LOCK_VIOLATION || err == windows.ERROR_SHARING_VIOLATION {
			return true, nil
		}
		return false, err
	}
	engineLock = f
	return false, nil
}

func enginesDir() string { return filepath.Join(defaultDataDir(), "engines") }

func engineFile(pid int) string { return filepath.Join(enginesDir(), strconv.Itoa(pid)) }

// registerEngine records this process as a running engine.
func registerEngine() {
	if err := os.MkdirAll(enginesDir(), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(engineFile(os.Getpid()), []byte("engine\n"), 0o600)
}

// unregisterEngine removes this process's record.
func unregisterEngine() { _ = os.Remove(engineFile(os.Getpid())) }

// otherEngines lists the pids of other running engines of this account, and removes stale records.
func otherEngines() []int {
	ents, err := os.ReadDir(enginesDir())
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(strings.TrimSpace(e.Name()))
		if err != nil || pid <= 0 {
			continue
		}
		if pid == os.Getpid() {
			continue
		}
		if processIsSeshSwap(pid) {
			out = append(out, pid)
		} else {
			_ = os.Remove(filepath.Join(enginesDir(), e.Name()))
		}
	}
	return out
}

// waitForProcess waits until pid ends. opened is true if it waited (the process has ended). If the
// process could not be opened, gone says the error means there is no such process.
func waitForProcess(pid int) (opened, gone bool) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false, err == windows.ERROR_INVALID_PARAMETER
	}
	_, _ = windows.WaitForSingleObject(h, windows.INFINITE)
	windows.CloseHandle(h)
	return true, false
}
