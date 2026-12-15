package main

import "golang.org/x/sys/windows"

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
