package main

// Closing a console window ends every program attached to it, 5 s after Windows says so, and a
// program can't reliably let go of its console in that time. So on Windows the window is a thin
// front: it starts a second copy of this program (the engine: wallet, monero-wallet-rpc, router
// control) with no console and relays its output. If the window is closed, killed or Ctrl-C'd, the
// engine notices (watchParent) and quits as if asked to: at once when no swap is open, otherwise
// after finishing the swap in the background with a tray icon.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// frontBackgroundMark is the line the engine prints when it carries on without the window.
const frontBackgroundMark = "\x01background"

// runFront runs the engine and relays its output until it ends. ok is false if the engine
// couldn't be started; the caller then runs everything in this process.
func runFront(dir string) (code int, ok bool) {
	exe, err := os.Executable()
	if err != nil {
		return 0, false
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, false
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return 0, false
	}
	args := append([]string{"-engine-of", strconv.Itoa(os.Getpid())}, os.Args[1:]...)
	var cmd *exec.Cmd
	for _, flags := range []uint32{
		windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
		windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	} {
		cmd = exec.Command(exe, args...)
		cmd.Stdout, cmd.Stderr = pw, pw
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
		if err = cmd.Start(); err == nil {
			break
		}
	}
	pw.Close()
	if err != nil {
		pr.Close()
		return 0, false
	}
	consoleTitle("SeshSwap Testnet " + version)

	handedOver := make(chan struct{})
	go func() {
		r := bufio.NewReader(pr)
		for {
			line, err := r.ReadString('\n')
			if line == frontBackgroundMark+"\n" {
				close(handedOver)
				io.Copy(io.Discard, r)
				return
			}
			fmt.Print(line)
			if err != nil {
				return
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	for {
		select {
		case err := <-done:
			if ee, isExit := err.(*exec.ExitError); isExit {
				return ee.ExitCode(), true
			}
			return 0, true
		case <-handedOver:
			return 0, true
		case <-sigs:
			// Ask the engine to quit; it decides (see superviseQuit) and the window follows it.
			_ = os.WriteFile(filepath.Join(dir, "stop-request"), []byte("stop\n"), 0o600)
		}
	}
}

// watchParent calls onExit when the process pid ends.
func watchParent(pid int, onExit func()) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		onExit() // already gone
		return
	}
	go func() {
		_, _ = windows.WaitForSingleObject(h, windows.INFINITE)
		windows.CloseHandle(h)
		onExit()
	}()
}
