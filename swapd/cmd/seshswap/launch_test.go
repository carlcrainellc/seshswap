package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeOurs(t *testing.T, dir, listen string, pid int) {
	t.Helper()
	_ = os.WriteFile(filepath.Join(dir, "seshswap.pid"), []byte(strconv.Itoa(pid)+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "api.json"), []byte(`{"listen":"`+listen+`"}`), 0o600)
}

func TestOurRunningNeedsLivePidAndMatchingAddress(t *testing.T) {
	if !pidIsSeshSwap(os.Getpid()) {
		t.Skip("test binary isn't named seshswap*")
	}
	dir := t.TempDir()
	if ourRunning(dir, "127.0.0.1:7676") {
		t.Fatal("nothing written yet")
	}
	writeOurs(t, dir, "127.0.0.1:7676", os.Getpid())
	if !ourRunning(dir, "127.0.0.1:7676") {
		t.Fatal("live pid + same address should be ours")
	}
	if ourRunning(dir, "127.0.0.1:7677") {
		t.Fatal("different address must not match")
	}
	writeOurs(t, dir, "127.0.0.1:7676", 0x7ffffff0) // no such process
	if ourRunning(dir, "127.0.0.1:7676") {
		t.Fatal("a dead pid is not a running copy")
	}
	if a, ok := ourListen(dir); ok {
		t.Fatalf("ourListen found %q for a dead pid", a)
	}
	writeOurs(t, dir, "127.0.0.1:7699", os.Getpid())
	if a, ok := ourListen(dir); !ok || a != "127.0.0.1:7699" {
		t.Fatalf("ourListen = %q %v", a, ok)
	}
}

// Another Windows account's wallet (a different data dir) holding 7676 is not ours.
func TestOtherUsersCopyIsNotOurs(t *testing.T) {
	mine, theirs := t.TempDir(), t.TempDir()
	writeOurs(t, theirs, "127.0.0.1:7676", os.Getpid())
	if ourRunning(mine, "127.0.0.1:7676") {
		t.Fatal("my data dir has no running copy")
	}
}

func TestFreeLoopbackPortSkipsBusyOnes(t *testing.T) {
	hold, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer hold.Close()
	p := hold.Addr().(*net.TCPAddr).Port
	got, err := freeLoopbackPort(p, p)
	if err != nil {
		t.Fatal(err)
	}
	if got == "127.0.0.1:"+strconv.Itoa(p) {
		t.Fatal("returned the busy port")
	}
	if !strings.HasPrefix(got, "127.0.0.1:") {
		t.Fatal(got)
	}
}

func TestWithLaunchSecret(t *testing.T) {
	dir := t.TempDir()
	if got := withLaunchSecret("http://127.0.0.1:7676/", dir); got != "http://127.0.0.1:7676/" {
		t.Fatal(got)
	}
	_ = os.WriteFile(filepath.Join(dir, "launch-secret"), []byte("abc123\n"), 0o600)
	if got := withLaunchSecret("http://127.0.0.1:7676/", dir); got != "http://127.0.0.1:7676/#abc123" {
		t.Fatal(got)
	}
}
