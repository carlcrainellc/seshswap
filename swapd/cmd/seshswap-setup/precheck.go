//go:build seshswap_setup

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// Two checks before setup changes anything (found in the 1 Dec 2026 Windows QA):
//
//   - Free space. Setup used to start writing and could stop halfway on a full disk,
//     with Rusty's service already stopped for its update.
//   - An open swap. Setup closed a running wallet without asking, even in the middle
//     of a swap. The swap is saved and carries on when the wallet opens again, but it
//     can't take its next step while the wallet is closed, so setup now asks first.

// spaceMargin is extra room on top of the files themselves (Rusty's own unpacking,
// the temp copy of rusty-setup.exe, Windows' write-behind).
const spaceMargin = 300 << 20

// payloadBytes is the size of everything setup will write.
func payloadBytes() int64 {
	var n int64
	_ = fs.WalkDir(payload, "payload", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

func freeBytes(dir string) (int64, error) {
	// The folder may not exist yet: check its drive root.
	root := filepath.VolumeName(dir) + `\`
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0, err
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &total, &free); err != nil {
		return 0, err
	}
	return int64(avail), nil
}

// checkFreeSpace needs room for the wallet and Rusty (twice the payload plus a margin
// when both go on the same drive) and for the temp copy of Rusty's installer.
func checkFreeSpace(walletDir, rustyDir string) error {
	need := map[string]int64{}
	pay := payloadBytes()
	add := func(dir string, n int64) {
		v := strings.ToUpper(filepath.VolumeName(dir))
		if v == "" {
			return
		}
		need[v] += n
	}
	add(walletDir, pay+spaceMargin)
	add(rustyDir, pay)
	add(os.TempDir(), pay)
	for vol, n := range need {
		have, err := freeBytes(vol)
		if err != nil {
			fmt.Printf("Couldn't read the free space on %s (%v); carrying on.\n", vol, err)
			continue
		}
		if have < n {
			return fmt.Errorf("not enough free space on drive %s setup needs about %d MB and %d MB are free. Nothing was changed. Free some space and run setup again", vol, (n+(1<<20)-1)>>20, have>>20)
		}
	}
	return nil
}

// walletRunning: seshswap.exe in dir is in use (Windows won't open a running .exe for writing).
func walletRunning(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "seshswap.exe"), os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		return false
	}
	return !errors.Is(err, fs.ErrNotExist)
}

// openSwapCount reads %LOCALAPPDATA%\SeshSwap\open-swaps, which a running wallet keeps
// while it has unfinished swaps (cmd/seshswap/openswaps.go).
func openSwapCount() int {
	b, err := os.ReadFile(filepath.Join(os.Getenv("LOCALAPPDATA"), "SeshSwap", "open-swaps"))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

var (
	errOpenSwapKept      = errors.New("left SeshSwap running because a swap is open. Nothing was changed. Run setup again when the swap is done (or answer y to close it anyway)")
	errOpenSwapKeptQuiet = errors.New("left SeshSwap running because a swap is open. Nothing was changed. Run setup again when the swap is done, or run it without -quiet and answer y to close the wallet anyway")
)

// confirmCloseWithOpenSwap asks before closing a wallet in the middle of a swap.
// With -quiet there is nobody to ask, so setup leaves it running and stops.
func confirmCloseWithOpenSwap(dir string, quiet bool) error {
	if !walletRunning(dir) {
		return nil
	}
	n := openSwapCount()
	if n == 0 {
		return nil
	}
	what := "A swap is"
	if n > 1 {
		what = fmt.Sprintf("%d swaps are", n)
	}
	fmt.Printf("%s still open in SeshSwap. To update, setup has to close the wallet.\n", what)
	fmt.Println("The swap is saved and picks up where it left off when you open SeshSwap again,")
	fmt.Println("but it can't take its next step while the wallet is closed. If it waits past its")
	fmt.Println("deadline, the refund path is used instead.")
	if quiet {
		return errOpenSwapKeptQuiet
	}
	fmt.Print("Close SeshSwap and update now? [y/N] ")
	ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(ans)); a == "y" || a == "yes" {
		return nil
	}
	return errOpenSwapKept
}
