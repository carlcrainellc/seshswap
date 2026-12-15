// Command seshswap is the one-download build of the SeshSwap wallet, for
// Linux and for Windows.
//
// It runs the wallet page on 127.0.0.1 with the testnet settings built in,
// starts the bundled monero-wallet-rpc (stagenet) and stops it on exit, uses
// a Session Router for private swaps (on Linux the bundled one, on Windows
// Rusty's service; see os_linux.go and os_windows.go), and opens your browser.
// Nothing to edit: an optional config.json in the data dir overrides any setting.
//
// Testnets only (Arbitrum Sepolia, Sepolia, Monero stagenet). Not audited.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	// Mozilla roots, used only when the system has no CA bundle (minimal installs).
	_ "golang.org/x/crypto/x509roots/fallback"

	"github.com/carlcrainellc/seshswap/swapd/internal/srouter"
	"github.com/carlcrainellc/seshswap/swapd/internal/sysdns"
	"github.com/carlcrainellc/seshswap/swapd/internal/wallet"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

// Public Monero stagenet nodes, tried in order; the first one that answers
// as a synced stagenet node is used. Override with "xmrDaemonRpc" (one node)
// or "xmrDaemons" (your own list) in config.json.
var defaultDaemons = []string{
	"http://node.monerodevs.org:38089",
	"http://node2.monerodevs.org:38089",
	"http://node3.monerodevs.org:38089",
	"http://stagenet.xmr-tw.org:38081",
	"http://xmr-lux.boldsuck.org:38081",
	"http://node.sethforprivacy.com:38089",
}

// stagenetFloor is a restore height used only when no node answers at first
// start, so a new wallet doesn't scan stagenet from block 1 (about 1 Nov
// 2026; no SeshSwap wallet is older).
const stagenetFloor = 2240000

// config is the wallet config plus a few launcher-only keys.
type config struct {
	wallet.Config
	XmrDaemons      []string `json:"xmrDaemons,omitempty"`      // stagenet nodes to try (default: defaultDaemons)
	MoneroWalletRPC string   `json:"moneroWalletRpc,omitempty"` // path to monero-wallet-rpc (default: the bundled one)
	OpenBrowser     *bool    `json:"openBrowser,omitempty"`     // default true
	MoneroLogLevel  int      `json:"moneroLogLevel,omitempty"`  // monero-wallet-rpc --log-level (0-4), default 0
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case sysdns.HelperArg:
			os.Exit(sysdns.RunHelper(os.Args[2:]))
		case srouter.GuardArg:
			srouter.RunGuard(os.Args[2:])
		case routerWatchArg:
			os.Exit(routerWatchMain(os.Args[2:]))
		case "setup-router":
			os.Exit(setupRouter())
		case "check":
			code := check()
			pauseIfOwnConsole(true)
			os.Exit(code)
		case "stop":
			dir, now := stopArgs(os.Args[2:])
			os.Exit(stopRunning(dir, now))
		case "open":
			os.Exit(openRunning(dataDirFromArgs(os.Args[2:])))
		case "version", "--version", "-version":
			fmt.Println("seshswap", version)
			return
		}
	}
	code := run()
	pauseIfOwnConsole(code != 0)
	os.Exit(code)
}

func bundleDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return filepath.Dir(exe)
}

func dataDirFromArgs(args []string) string {
	d, _ := stopArgs(args)
	return d
}

// stopArgs reads the options of `seshswap stop` and `seshswap open`: -data DIR, and -now (quit
// even with a swap open).
func stopArgs(args []string) (dir string, now bool) {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	d := fs.String("data", defaultDataDir(), "data directory")
	n := fs.Bool("now", false, "quit now, even with a swap open")
	fs.SetOutput(io.Discard)
	_ = fs.Parse(args)
	return *d, *n
}

// tolerantWriter passes writes on but never reports an error: the window's pipe breaks when the
// window is closed, and the log file must keep getting lines.
type tolerantWriter struct{ w io.Writer }

func (t tolerantWriter) Write(p []byte) (int, error) {
	_, _ = t.w.Write(p)
	return len(p), nil
}

// countOpen is open(), or -1 if it takes longer than limit.
func countOpen(open func() int, limit time.Duration) int {
	c := make(chan int, 1)
	go func() { c <- open() }()
	select {
	case n := <-c:
		return n
	case <-time.After(limit):
		return -1
	}
}

// superviseQuit handles quit requests. With no open swap it cancels the program's context at once.
// With one it asks background(n) to keep going: if that works (Windows), the program stays up until
// open() reports no open swap, checked every poll; if not, it quits as before. A quit request that
// says now ends the program regardless.
func superviseQuit(ctx context.Context, cancel context.CancelFunc, req <-chan bool, open func() int, background func(n int) bool, poll time.Duration) {
	t := time.NewTicker(poll)
	defer t.Stop()
	inBackground := false
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-req:
			if inBackground && !now {
				continue
			}
			n := 0
			if !now {
				// The wallet's lock may be busy for a while; if it is, don't risk a swap.
				if n = countOpen(open, 2*time.Second); n < 0 {
					n = 1
				}
			}
			if n == 0 {
				cancel()
				return
			}
			if !background(n) {
				cancel()
				return
			}
			log.Printf("quit requested with %d open swap(s); finishing in the background", n)
			inBackground = true
		case <-t.C:
			if inBackground && countOpen(open, 2*time.Second) == 0 {
				log.Print("no open swaps left; quitting")
				cancel()
				return
			}
		}
	}
}

func run() int {
	cfgPath := flag.String("config", "", "config JSON with overrides (default: <data>/config.json if it exists)")
	data := flag.String("data", "", "data directory (default "+defaultDataDir()+")")
	listen := flag.String("listen", "", "page address, 127.0.0.1:port (default 127.0.0.1:7676)")
	noBrowser := flag.Bool("no-browser", false, "don't open the browser; just print the address")
	engineOf := flag.Int("engine-of", 0, "internal: run as the background part of the window with this process id (Windows)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "SeshSwap %s (testnet)\n\n%s\nOptions:\n", version, usage)
		flag.PrintDefaults()
	}
	flag.Parse()

	dir := *data
	if dir == "" {
		dir = defaultDataDir()
	}
	if *engineOf == 0 {
		// Windows: the window is a thin front for a copy of this program that has no console, so
		// closing the window doesn't end a swap that is still open (see front_windows.go).
		if code, ok := runFront(dir); ok {
			return code
		}
	}
	if busy, err := lockEngine(dir); err != nil {
		// Without the lock another engine could start on the same data directory.
		fmt.Fprintln(os.Stderr, "seshswap: can't lock the data directory; not starting:", err)
		return 1
	} else if busy {
		// Another SeshSwap already runs on this data directory: open that one and leave it alone.
		pageURL := "http://" + defaultListen + "/"
		if a, ok := ourListen(dir); ok {
			pageURL = "http://" + a + "/"
		}
		fmt.Println("SeshSwap is already running at", pageURL)
		if !*noBrowser {
			openBrowser(withLaunchSecret(pageURL, dir))
		}
		return 0
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "seshswap:", err)
		return 1
	}
	logf, err := os.OpenFile(filepath.Join(dir, "logs", "seshswap.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		defer logf.Close()
		log.SetOutput(io.MultiWriter(tolerantWriter{os.Stderr}, logf))
	}
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("seshswap: ")

	bdir := bundleDir()
	cfg := config{Config: wallet.Config{Listen: "127.0.0.1:7676"}}
	path := *cfgPath
	if path == "" {
		if p := filepath.Join(dir, "config.json"); fileExists(p) {
			path = p
		}
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			log.Print(err)
			return 1
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			log.Printf("%s: %v", path, err)
			return 1
		}
		log.Printf("settings from %s", path)
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	cfg.DataDir = dir
	open := !*noBrowser && (cfg.OpenBrowser == nil || *cfg.OpenBrowser)
	explicit := *listen != "" || cfg.Listen != defaultListen
	if !explicit {
		// A copy of ours may have moved to another port last time (see below).
		if a, ok := ourListen(dir); ok {
			cfg.Listen = a
		}
	}
	pageURL := "http://" + cfg.Listen + "/"

	// Already running (as this user)? Open that one instead of starting a second copy.
	if ln, err := net.Listen("tcp", cfg.Listen); err != nil {
		if ourRunning(dir, cfg.Listen) {
			fmt.Println("SeshSwap is already running at", pageURL)
			if open {
				openBrowser(withLaunchSecret(pageURL, dir))
			}
			return 0
		}
		if explicit {
			log.Printf("can't use %s: %v (another program, or another Windows account, has that port; start with -listen 127.0.0.1:<port>)", cfg.Listen, err)
			return 1
		}
		// Someone else holds the default port: another program, or another Windows
		// account on this computer running its own wallet. Never open theirs.
		free, ferr := freeLoopbackPort(7677, 7699)
		if ferr != nil {
			log.Printf("can't find a free port: %v", ferr)
			return 1
		}
		log.Printf("%s is in use by another program or account; using %s", cfg.Listen, free)
		cfg.Listen = free
		pageURL = "http://" + cfg.Listen + "/"
	} else {
		ln.Close()
	}

	platformRouter(&cfg, bdir)
	// Windows: start Rusty's Session Router service now, stop it when we quit.
	stopRouter := startRouterLife(&cfg, dir)
	defer stopRouter()

	// Quitting (Ctrl-C, closing the window, `seshswap stop`) goes through superviseQuit: with no
	// open swap it ends the program; with one, Windows keeps the wallet and router running in the
	// background until the swap is finished.
	ctx, cancelApp := context.WithCancel(context.Background())
	defer cancelApp()
	quitReq := make(chan bool, 8) // true: quit now, even with a swap open
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case sig := <-sigs:
				log.Printf("quit requested (%v)", sig)
				select {
				case quitReq <- false:
				default:
				}
			}
		}
	}()
	watchStop(ctx, filepath.Join(dir, "stop-request"), func(now bool) {
		select {
		case quitReq <- now:
		default:
		}
	})
	var srv atomic.Pointer[wallet.Server]
	defer leaveBackground()
	go superviseQuit(ctx, cancelApp, quitReq, func() int {
		if s := srv.Load(); s != nil {
			return s.OpenSwaps()
		}
		return 0
	}, func(n int) bool {
		return enterBackground(n, dir)
	}, 3*time.Second)
	if *engineOf > 0 {
		// The window ended (closed, killed, Ctrl-C): quit as if asked to.
		watchParent(*engineOf, func() {
			select {
			case quitReq <- false:
			default:
			}
		})
	}

	// Monero: the bundled monero-wallet-rpc, unless the config points at one.
	var mon *moneroRPC
	if cfg.XmrWalletRPC == "" {
		bin := cfg.MoneroWalletRPC
		if bin == "" {
			bin = filepath.Join(bdir, "monero", "monero-wallet-rpc"+exeSuffix)
		}
		if cfg.XmrNet == "" {
			cfg.XmrNet = "stagenet"
		}
		daemons := cfg.XmrDaemons
		if cfg.XmrDaemonRPC != "" {
			daemons = []string{cfg.XmrDaemonRPC}
		} else if len(daemons) == 0 {
			daemons = defaultDaemons
		}
		d, err := pickDaemon(ctx, daemons, string(cfg.XmrNet))
		firstOK := err == nil
		if err != nil {
			log.Printf("Monero: %v; trying %s anyway (XMR balance stays empty until a node answers)", err, daemons[0])
			d = daemons[0]
			if cfg.XmrRestoreHeight == 0 && cfg.XmrNet == "stagenet" {
				cfg.XmrRestoreHeight = stagenetFloor
			}
		} else {
			log.Printf("Monero %s node: %s", cfg.XmrNet, d)
		}
		// The wallet and the engine talk to a local switch that moves to the next
		// healthy node when this one stops answering (see xmrnodes.go).
		ns := newNodeSwitch(daemons, string(cfg.XmrNet), d, firstOK)
		if purl, perr := ns.start(ctx); perr != nil {
			log.Printf("Monero node switch: %v (using %s directly)", perr, d)
		} else {
			d = purl
			wallet.MoneroNodeStatus = ns.Info
		}
		cfg.XmrDaemonRPC = d
		mon, err = startMonero(ctx, bin, dir, d, string(cfg.XmrNet), cfg.MoneroLogLevel)
		if err != nil {
			log.Printf("Monero wallet: %v (ETH and USDC still work; XMR and swaps won't)", err)
		} else {
			cfg.XmrWalletRPC = mon.URL()
			defer mon.Stop()
		}
	}

	cfg.ApplyChain()
	log.Printf("SeshSwap %s, %s (chain id %d)", version, cfg.ChainLabel, cfg.ChainID)
	cfg.AppVersion = version
	consoleTitle("SeshSwap Testnet " + version)
	s := wallet.NewServer(cfg.Config)
	srv.Store(s)
	if err := wallet.WriteAPIFile(cfg.DataDir, cfg.Listen); err != nil {
		log.Print(err)
	}
	pidFile := filepath.Join(dir, "seshswap.pid")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer os.Remove(pidFile)
	openFile := filepath.Join(dir, openSwapsFile)
	go markOpenSwaps(ctx, openFile, s.OpenSwaps, 5*time.Second)
	defer os.Remove(openFile)

	go func() {
		if !pageUp(pageURL, 20*time.Second) {
			return
		}
		// The link carries a one-time secret after the #: only this user's
		// browser can open the wallet page (see internal/wallet/session.go).
		link := pageURL + "#" + s.LaunchSecret()
		fmt.Println()
		fmt.Println("SeshSwap is running. Open it with this link (works once; run `seshswap open` for a new one):")
		fmt.Println("  " + link)
		fmt.Println("Keep this running while you use the wallet. Ctrl-C (or `seshswap stop`) quits; with a swap open it finishes the swap in the background first.")
		if open {
			openBrowser(link)
		}
	}()
	err = s.ListenAndServe(ctx)
	s.LockWallet()
	mon.Stop() // also deferred, for early returns; a second call does nothing
	if err != nil {
		log.Print(err)
		return 1
	}
	log.Print("stopped")
	return 0
}

const defaultListen = "127.0.0.1:7676"

// ourListen: the address a running copy of ours (this user's data directory)
// is on, from api.json, if its process is still alive.
func ourListen(dir string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "api.json"))
	if err != nil {
		return "", false
	}
	var a struct {
		Listen string `json:"listen"`
	}
	if json.Unmarshal(b, &a) != nil || a.Listen == "" || !ourRunning(dir, a.Listen) {
		return "", false
	}
	return a.Listen, true
}

// ourRunning: the process in this data directory's seshswap.pid is a live
// SeshSwap and api.json says it is on listen. Another account's copy has its own
// data directory, so it never matches.
func ourRunning(dir, listen string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "seshswap.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 || !pidIsSeshSwap(pid) {
		return false
	}
	a, err := os.ReadFile(filepath.Join(dir, "api.json"))
	if err != nil {
		return false
	}
	var j struct {
		Listen string `json:"listen"`
	}
	return json.Unmarshal(a, &j) == nil && j.Listen == listen
}

// withLaunchSecret adds the one-time secret from the data directory to u.
func withLaunchSecret(u, dir string) string {
	if sec := wallet.ReadLaunchSecret(dir); sec != "" {
		return u + "#" + sec
	}
	return u
}

// freeLoopbackPort returns the first free 127.0.0.1 port in [lo, hi].
func freeLoopbackPort(lo, hi int) (string, error) {
	for p := lo; p <= hi; p++ {
		a := "127.0.0.1:" + strconv.Itoa(p)
		if ln, err := net.Listen("tcp", a); err == nil {
			ln.Close()
			return a, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	return ln.Addr().String(), nil
}

// openRunning is `seshswap open`: open the running wallet's page with a fresh link.
func openRunning(dir string) int {
	a, ok := ourListen(dir)
	if !ok {
		fmt.Println("SeshSwap isn't running. Start it from the Start menu (or run seshswap).")
		return 1
	}
	u := withLaunchSecret("http://"+a+"/", dir)
	fmt.Println("Opening", "http://"+a+"/")
	openBrowser(u)
	return 0
}

func selfCommand() string {
	exe, err := os.Executable()
	if err != nil {
		return "./seshswap"
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func pageUp(u string, wait time.Duration) bool {
	c := &http.Client{Timeout: 2 * time.Second}
	end := time.Now().Add(wait)
	for {
		if resp, err := c.Get(u); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return true
			}
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

var errNoDaemon = errors.New("no Monero node answered")
