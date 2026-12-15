package main

// The Session Router (Rusty's service) runs only while SeshSwap is open.
//
// The service is installed with a manual start. SeshSwap starts it when it opens and stops it when
// it quits (which also lets Rusty put routes and DNS back). If SeshSwap is killed or crashes, a
// small watcher process (this program, started with the "router-watch" argument) notices that the
// wallet's process has ended and stops the service. A reboot also leaves it stopped, because it
// never starts by itself.

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const routerWatchArg = "router-watch"

const watchPidFile = "router-watch.pid"

var lifeTimes = restartTimes{stop: 30 * time.Second, start: 45 * time.Second, poll: 500 * time.Millisecond}

const msgNotAllowed = "This Windows account isn't allowed to start Rusty's Session Router service, so there's no private connection. Ask the account that installed it, or an administrator, to allow this account (see C:\\Rusty\\README.txt)."

// withService runs f on Rusty's service with start, stop and query rights.
func withService(f func(c svcCtl) error) error {
	m, h, err := openRusty(svcRights)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(m)
	defer windows.CloseServiceHandle(h)
	return f(scmCtl{h})
}

// startRouterLife starts Rusty's service (in the background, so the wallet page isn't held up) and
// a watcher that stops it if SeshSwap dies. It returns the function that stops the router on quit.
func startRouterLife(cfg *config, dir string) func() {
	noop := func() {}
	if cfg.ExitRouterRPC != rustyRPC {
		return noop // the user's own router; not ours to start or stop
	}
	svc := rustyService{}
	if !svc.Installed() {
		fmt.Println(rustyLabel + " isn't installed.")
		fmt.Println("Private swaps and exits need it. Install it with SeshSwap-setup.exe (or rusty-setup.exe).")
		fmt.Println("Balances and Get test coins work without it.")
		return noop
	}
	if !svc.Allowed() {
		log.Print("not allowed to start or stop Rusty's service")
		fmt.Println(msgNotAllowed)
		fmt.Println("Balances and Get test coins work without it.")
		return noop
	}
	registerEngine()
	if others := otherEngines(); len(others) == 0 {
		stopWatcher(dir) // a watcher left by an earlier run; not one that belongs to a running SeshSwap
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := withService(func(c svcCtl) error { return ensureRunning(ctx, c, lifeTimes) }); err != nil {
			if ctx.Err() == nil {
				log.Printf("Session Router service: %v", err)
				fmt.Println(rustyLabel + " didn't start: " + err.Error())
				fmt.Println("Use Restart router in Settings, or start it from an admin PowerShell:  sc.exe start RustySessionRouter")
			}
			return
		}
		log.Print("Session Router service started")
	}()
	w := startWatcher(dir)
	return func() {
		cancel()
		<-done
		unregisterEngine()
		if others := otherEngines(); len(others) > 0 {
			// Another SeshSwap of this Windows account still runs (another data directory). Leave
			// the router to it; its own watcher stops the router when it ends.
			log.Printf("Session Router service left running: SeshSwap pid %v still running", others)
			if w != nil {
				_ = w.Kill()
				_ = os.Remove(filepath.Join(dir, watchPidFile))
			}
			return
		}
		if err := withService(func(c svcCtl) error {
			sctx, scancel := context.WithTimeout(context.Background(), lifeTimes.stop+5*time.Second)
			defer scancel()
			return stopService(sctx, c, lifeTimes)
		}); err != nil {
			// The watcher stays and tries again once this process has exited.
			log.Printf("Session Router service: %v", err)
			return
		}
		log.Print("Session Router service stopped")
		if w != nil {
			_ = w.Kill()
			_ = os.Remove(filepath.Join(dir, watchPidFile))
		}
	}
}

// startWatcher runs "seshswap router-watch <our pid> <data dir>" detached from our console, so it
// outlives us. It leaves our job (if we run in one that allows it) so a launcher that kills our
// process tree does not kill it too.
func startWatcher(dir string) *os.Process {
	exe, err := os.Executable()
	if err != nil {
		log.Printf("router watcher: %v", err)
		return nil
	}
	flags := []uint32{
		windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
		windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	for _, f := range flags {
		cmd := exec.Command(exe, routerWatchArg, strconv.Itoa(os.Getpid()), dir)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: f, HideWindow: true}
		if err = cmd.Start(); err == nil {
			_ = os.WriteFile(filepath.Join(dir, watchPidFile), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
			p := cmd.Process
			return p
		}
	}
	log.Printf("router watcher: %v (the router stops when SeshSwap quits, but not if SeshSwap is killed)", err)
	return nil
}

// stopWatcher ends a watcher left by an earlier run, so it can't stop the router this run starts.
func stopWatcher(dir string) {
	b, err := os.ReadFile(filepath.Join(dir, watchPidFile))
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || perr != nil || pid <= 0 || pid == os.Getpid() || !processIsSeshSwap(pid) {
		return
	}
	if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
		_ = windows.TerminateProcess(h, 0)
		windows.CloseHandle(h)
	}
	_ = os.Remove(filepath.Join(dir, watchPidFile))
}

// routerWatchMain is the watcher: it waits for the SeshSwap process to end, then stops the service.
func routerWatchMain(args []string) int {
	if len(args) < 2 {
		return 2
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 0 {
		return 2
	}
	dir := args[1]
	if f, err := os.OpenFile(filepath.Join(dir, "logs", "seshswap.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		defer f.Close()
		log.SetOutput(f)
	}
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("router-watch: ")
	waitParentEnd(pid, waitForProcess, processIsSeshSwap, 2*time.Second, func() {
		log.Printf("can't tell yet whether SeshSwap (pid %d) has ended; checking again", pid)
	})
	if b, err := os.ReadFile(filepath.Join(dir, watchPidFile)); err == nil {
		if w, e := strconv.Atoi(strings.TrimSpace(string(b))); e == nil && w != os.Getpid() && processIsSeshSwap(w) {
			log.Printf("a newer watcher (pid %d) looks after the router; leaving it", w)
			return 0
		}
	}
	if others := otherEngines(); len(others) > 0 {
		log.Printf("SeshSwap (pid %d) ended, but pid %v is still running; leaving Rusty's service", pid, others)
		return 0
	}
	err = withService(func(c svcCtl) error {
		ctx, cancel := context.WithTimeout(context.Background(), lifeTimes.stop+5*time.Second)
		defer cancel()
		st, serr := c.State()
		if serr == nil && st == svcStopped {
			return nil
		}
		log.Printf("SeshSwap (pid %d) ended; stopping Rusty's service", pid)
		return stopService(ctx, c, lifeTimes)
	})
	if err != nil {
		log.Print(err)
		return 1
	}
	if b, err := os.ReadFile(filepath.Join(dir, watchPidFile)); err == nil && strings.TrimSpace(string(b)) == strconv.Itoa(os.Getpid()) {
		_ = os.Remove(filepath.Join(dir, watchPidFile))
	}
	return 0
}
