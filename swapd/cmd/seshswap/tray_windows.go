package main

// Quitting with a swap open: the wallet and Rusty's service keep running until the swap is finished.
// enterBackground shows a notice and a notification-area (tray) icon and lets go of the console, so
// closing the console window doesn't end the program. leaveBackground removes the icon at exit.

import (
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	trayNotice = "SeshSwap is finishing your swap in the background and will close by itself when it is done. Don't shut down the computer until then, or you can lose coins."
	trayTip    = "SeshSwap is finishing a swap. It closes by itself when done."

	wmApp           = 0x8000
	wmTray          = wmApp + 1
	wmCommand       = 0x0111
	wmClose         = 0x0010
	wmDestroy       = 0x0002
	wmNull          = 0x0000
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4
	nifInfo    = 0x10

	niifInfo = 0x1

	mfString = 0x0
	mfGrayed = 0x1

	tpmRightButton = 0x2

	idiApplication = 32512

	cmdOpen = 1
	cmdInfo = 2
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	kern32  = windows.NewLazySystemDLL("kernel32.dll")

	pRegisterClassEx   = user32.NewProc("RegisterClassExW")
	pCreateWindowEx    = user32.NewProc("CreateWindowExW")
	pDefWindowProc     = user32.NewProc("DefWindowProcW")
	pDestroyWindow     = user32.NewProc("DestroyWindow")
	pGetMessage        = user32.NewProc("GetMessageW")
	pTranslateMessage  = user32.NewProc("TranslateMessage")
	pDispatchMessage   = user32.NewProc("DispatchMessageW")
	pPostMessage       = user32.NewProc("PostMessageW")
	pPostQuitMessage   = user32.NewProc("PostQuitMessage")
	pLoadIcon          = user32.NewProc("LoadIconW")
	pCreatePopupMenu   = user32.NewProc("CreatePopupMenu")
	pAppendMenu        = user32.NewProc("AppendMenuW")
	pTrackPopupMenu    = user32.NewProc("TrackPopupMenu")
	pDestroyMenu       = user32.NewProc("DestroyMenu")
	pGetCursorPos      = user32.NewProc("GetCursorPos")
	pSetForeground     = user32.NewProc("SetForegroundWindow")
	pRegisterWindowMsg = user32.NewProc("RegisterWindowMessageW")
	pShellNotifyIcon   = shell32.NewProc("Shell_NotifyIconW")
	pExtractIcon       = shell32.NewProc("ExtractIconW")
	pGetModuleHandle   = kern32.NewProc("GetModuleHandleW")
	pFreeConsole       = kern32.NewProc("FreeConsole")
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type winPoint struct{ x, y int32 }

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      winPoint
}

type notifyIconData struct {
	size            uint32
	hwnd            uintptr
	id              uint32
	flags           uint32
	callbackMessage uint32
	icon            uintptr
	tip             [128]uint16
	state           uint32
	stateMask       uint32
	info            [256]uint16
	timeout         uint32
	infoTitle       [64]uint16
	infoFlags       uint32
	guid            [16]byte
	balloonIcon     uintptr
}

var bg struct {
	mu      sync.Mutex
	on      bool
	hwnd    uintptr
	done    chan struct{}
	dir     string
	icon    uintptr
	taskbar uintptr
}

func copyUTF16(dst []uint16, s string) {
	u, _ := windows.UTF16FromString(s)
	if len(u) > len(dst) {
		u = append(u[:len(dst)-1], 0)
	}
	copy(dst, u)
}

func (bgs *notifyIconData) init() {
	bgs.size = uint32(unsafe.Sizeof(*bgs))
	bgs.hwnd = bg.hwnd
	bgs.id = 1
}

func trayAdd(withNotice bool) bool {
	var d notifyIconData
	d.init()
	d.flags = nifMessage | nifIcon | nifTip
	d.callbackMessage = wmTray
	d.icon = bg.icon
	copyUTF16(d.tip[:], trayTip)
	r, _, _ := pShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&d)))
	if r == 0 {
		return false
	}
	if withNotice {
		var m notifyIconData
		m.init()
		m.flags = nifInfo
		copyUTF16(m.infoTitle[:], "SeshSwap")
		copyUTF16(m.info[:], trayNotice)
		m.infoFlags = niifInfo
		_, _, _ = pShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&m)))
	}
	return true
}

func trayRemove() {
	var d notifyIconData
	d.init()
	_, _, _ = pShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
}

func openWallet() {
	exe, err := exePath()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "open", "-data", bg.dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func showMenu(hwnd uintptr) {
	m, _, _ := pCreatePopupMenu.Call()
	if m == 0 {
		return
	}
	defer pDestroyMenu.Call(m)
	info, _ := windows.UTF16PtrFromString("Finishing a swap in the background")
	open, _ := windows.UTF16PtrFromString("Open SeshSwap")
	_, _, _ = pAppendMenu.Call(m, mfString|mfGrayed, cmdInfo, uintptr(unsafe.Pointer(info)))
	_, _, _ = pAppendMenu.Call(m, mfString, cmdOpen, uintptr(unsafe.Pointer(open)))
	var p winPoint
	_, _, _ = pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	_, _, _ = pSetForeground.Call(hwnd)
	_, _, _ = pTrackPopupMenu.Call(m, tpmRightButton, uintptr(p.x), uintptr(p.y), 0, hwnd, 0)
	_, _, _ = pPostMessage.Call(hwnd, wmNull, 0, 0)
}

func wndProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch uint32(msg) {
	case wmTray:
		switch uint32(lp) & 0xFFFF {
		case wmLButtonDblClk:
			openWallet()
		case wmRButtonUp, wmContextMenu:
			showMenu(hwnd)
		}
		return 0
	case wmCommand:
		if wp&0xFFFF == cmdOpen {
			openWallet()
		}
		return 0
	case wmClose:
		_, _, _ = pDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		trayRemove()
		_, _, _ = pPostQuitMessage.Call(0)
		return 0
	}
	if bg.taskbar != 0 && uint32(msg) == uint32(bg.taskbar) {
		trayAdd(false) // Explorer restarted: put the icon back
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

// trayLoop owns the icon's window and message loop on one OS thread. ok reports whether the icon was added.
func trayLoop(ready chan<- bool, done chan<- struct{}) {
	runtime.LockOSThread()
	defer close(done)
	inst, _, _ := pGetModuleHandle.Call(0)
	cls, _ := windows.UTF16PtrFromString("SeshSwapTray")
	wc := wndClassEx{className: cls, instance: inst, wndProc: syscall.NewCallback(wndProc)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		log.Printf("tray icon: RegisterClassEx: %v", err)
		ready <- false
		return
	}
	title, _ := windows.UTF16PtrFromString("SeshSwap")
	hwnd, _, err := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		log.Printf("tray icon: CreateWindowEx: %v", err)
		ready <- false
		return
	}
	bg.hwnd = hwnd
	tb, _ := windows.UTF16PtrFromString("TaskbarCreated")
	bg.taskbar, _, _ = pRegisterWindowMsg.Call(uintptr(unsafe.Pointer(tb)))
	if exe, err := exePath(); err == nil {
		p, _ := windows.UTF16PtrFromString(exe)
		bg.icon, _, _ = pExtractIcon.Call(inst, uintptr(unsafe.Pointer(p)), 0)
	}
	if bg.icon <= 1 {
		bg.icon, _, _ = pLoadIcon.Call(0, idiApplication)
	}
	ok := trayAdd(true)
	ready <- ok
	if !ok {
		_, _, _ = pDestroyWindow.Call(hwnd)
		return
	}
	var m winMsg
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		_, _, _ = pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func exePath() (string, error) {
	var buf [windows.MAX_PATH]uint16
	n, err := windows.GetModuleFileName(0, &buf[0], uint32(len(buf)))
	if err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// enterBackground is called when the user quits with n swaps open. It shows the notice and the tray
// icon, after detaching from the console (afterDetach then points the log at the log file alone). It
// returns true even if the icon can't be shown: the swap still has to finish.
func enterBackground(n int, dir string, afterDetach func()) bool {
	bg.mu.Lock()
	defer bg.mu.Unlock()
	if bg.on {
		return true
	}
	bg.on, bg.dir = true, dir
	fmt.Println()
	fmt.Println("A swap is still open. SeshSwap will finish it in the background and close by itself when it is done.")
	fmt.Println("Don't shut down the computer until then, or you can lose coins.")
	detachConsole(afterDetach)
	ready := make(chan bool, 1)
	bg.done = make(chan struct{})
	go trayLoop(ready, bg.done)
	select {
	case ok := <-ready:
		if ok {
			log.Print("tray icon shown")
		} else {
			log.Print("tray icon not shown; the swap still finishes in the background")
		}
	case <-time.After(3 * time.Second):
		log.Print("tray icon: no answer in 3 s")
	}
	return true
}

var detachOnce sync.Once

// detachConsole lets go of the console, once. Closing the console window ends every program still
// attached to it, and Windows gives a program 5 s after that. afterDetach then points the log at
// the log file alone (the console is gone).
func detachConsole(afterDetach func()) {
	detachOnce.Do(func() {
		_, _, _ = pFreeConsole.Call()
		afterDetach()
		log.Print("detached from the console")
	})
}

// leaveBackground removes the tray icon when the program ends.
func leaveBackground() {
	bg.mu.Lock()
	defer bg.mu.Unlock()
	if !bg.on || bg.hwnd == 0 {
		return
	}
	_, _, _ = pPostMessage.Call(bg.hwnd, wmClose, 0, 0)
	select {
	case <-bg.done:
	case <-time.After(2 * time.Second):
	}
}
