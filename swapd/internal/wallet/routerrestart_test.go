package wallet

import (
	"context"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

type fakeService struct {
	installed bool
	mu        sync.Mutex
	restarts  []string // rpc argument of each Restart
	err       error
	block     chan struct{} // Restart waits on it when set
	entered   chan struct{}
}

func (f *fakeService) Installed() bool { return f.installed }

// stoppedService is installed and stopped (after a reboot, before delayed-auto start).
type stoppedService struct{ fakeService }

func (*stoppedService) Stopped() bool { return true }

// deniedService is installed but this account may not control it.
type deniedService struct{ fakeService }

func (*deniedService) Allowed() bool { return false }
func (f *fakeService) Restart(ctx context.Context, rpc string) error {
	f.mu.Lock()
	f.restarts = append(f.restarts, rpc)
	f.mu.Unlock()
	if f.entered != nil {
		close(f.entered)
	}
	if f.block != nil {
		<-f.block
	}
	return f.err
}
func (f *fakeService) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.restarts) }

func withService(t *testing.T, f *fakeService) {
	t.Helper()
	old := RouterServiceCtl
	RouterServiceCtl = f
	t.Cleanup(func() { RouterServiceCtl = old })
}

// openASwap puts one unfinished swap into the wallet, like the resume test does.
func openASwap(t *testing.T, s *Server) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vault == nil {
		t.Fatal("wallet not unlocked")
	}
	rec := &swap.Record{
		ID: "11223344556677889900aabbccddeeff", Role: swap.Taker, Phase: swap.TLocked,
		Value: big.NewInt(2e15), XMR: 500_000_000_000, MakerURL: "http://127.0.0.1:9",
		Swap: &eth.Swap{T1: 2000000000, T2: 2000008000, Grace: 21600, Value: big.NewInt(2e15)},
	}
	if err := s.vault.Store.Put("swap-"+rec.ID, rec); err != nil {
		t.Fatal(err)
	}
	eng := &swap.Engine{Role: swap.Taker, Store: s.vault.Store}
	if err := eng.Load(); err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	if s.openCount() != 1 {
		t.Fatalf("open swaps: %d", s.openCount())
	}
}

func TestRestartServiceWhenIdle(t *testing.T) {
	f := &fakeService{installed: true}
	withService(t, f)
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeExisting
	s.Cfg.ExitRouterRPC = "tcp://127.0.0.1:1190"

	_, st := do(t, h, "GET", "/v1/status", "", "")
	rr, _ := st["routerRestart"].(map[string]any)
	if rr == nil || rr["can"] != true || rr["kind"] != "service" || rr["blocked"] != nil {
		t.Fatalf("status %v", st["routerRestart"])
	}
	// The DNS probe's memory of a failure is forgotten after a restart.
	s.ext.markResult(errors.New("no route"))
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 200 || out["ok"] != true || out["message"] != msgRestartDone || out["kind"] != "service" {
		t.Fatalf("restart %d %v", code, out)
	}
	if f.count() != 1 || f.restarts[0] != "tcp://127.0.0.1:1190" {
		t.Fatalf("service restarts %v", f.restarts)
	}
	if e := s.ext.status(); e.Err != "" || e.DNS != "" {
		t.Fatalf("existing-router memory not cleared: %+v", e)
	}
}

func TestRestartRefusedWhileASwapIsOpen(t *testing.T) {
	f := &fakeService{installed: true}
	withService(t, f)
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeExisting
	openASwap(t, s)

	_, st := do(t, h, "GET", "/v1/status", "", "")
	rr := st["routerRestart"].(map[string]any)
	if rr["blocked"] != msgRestartOpenSwap || rr["can"] != true {
		t.Fatalf("status %v", rr)
	}
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 409 || out["error"] != msgRestartOpenSwap {
		t.Fatalf("restart with an open swap: %d %v", code, out)
	}
	if f.count() != 0 {
		t.Fatal("the router was restarted under an open swap")
	}
}

func TestStoppedServiceCanBeStartedWithASwapOpen(t *testing.T) {
	f := &stoppedService{fakeService{installed: true}}
	old := RouterServiceCtl
	RouterServiceCtl = f
	t.Cleanup(func() { RouterServiceCtl = old })
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeExisting
	s.Cfg.ExitRouterRPC = "tcp://127.0.0.1:1190"
	openASwap(t, s)

	_, st := do(t, h, "GET", "/v1/status", "", "")
	rr := st["routerRestart"].(map[string]any)
	if rr["can"] != true || rr["blocked"] != nil {
		t.Fatalf("status %v", rr)
	}
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 200 || out["ok"] != true {
		t.Fatalf("start a stopped service with an open swap: %d %v", code, out)
	}
	if f.count() != 1 {
		t.Fatalf("service restarts %v", f.restarts)
	}
}

func TestRestartOfYourOwnRouterIsRefusedPlainly(t *testing.T) {
	for name, ctl := range map[string]RouterService{"no service control": nil, "service not installed": &fakeService{installed: false}} {
		t.Run(name, func(t *testing.T) {
			old := RouterServiceCtl
			RouterServiceCtl = ctl
			defer func() { RouterServiceCtl = old }()
			s, _ := exitTestServer(t)
			h := s.Handler()
			s.Cfg.Transport = ModeExisting
			_, st := do(t, h, "GET", "/v1/status", "", "")
			rr := st["routerRestart"].(map[string]any)
			if rr["can"] != false || rr["kind"] != "other" || rr["note"] != msgRestartOther {
				t.Fatalf("status %v", rr)
			}
			code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
			if code != 409 || out["error"] != msgRestartOther {
				t.Fatalf("%d %v", code, out)
			}
			if !strings.Contains(msgRestartOther, "can't restart") || !strings.Contains(msgRestartOther, "you run yourself") {
				t.Fatal("the refusal must say plainly that it can't")
			}
		})
	}
}

func TestRestartOnADirectConnection(t *testing.T) {
	withService(t, &fakeService{installed: true})
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeDirect
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 409 || out["error"] != msgRestartDirect {
		t.Fatalf("%d %v", code, out)
	}
}

func TestRestartFailureIsReportedAndLeavesOtherStateAlone(t *testing.T) {
	f := &fakeService{installed: true, err: errors.New("it didn't stop in 60 s")}
	withService(t, f)
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeExisting
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 502 || !strings.HasPrefix(out["error"].(string), "Couldn't restart the router: it didn't stop") {
		t.Fatalf("%d %v", code, out)
	}
	// A failed restart is not "busy" forever.
	f.err = nil
	if code, _ := do(t, h, "POST", "/v1/router/restart", "{}", ""); code != 200 {
		t.Fatalf("second try: %d", code)
	}
}

func TestOnlyOneRestartAtATime(t *testing.T) {
	f := &fakeService{installed: true, block: make(chan struct{}), entered: make(chan struct{})}
	withService(t, f)
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeExisting
	done := make(chan int)
	go func() { c, _ := do(t, h, "POST", "/v1/router/restart", "{}", ""); done <- c }()
	<-f.entered
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 409 || out["error"] != msgRestartBusy {
		t.Fatalf("second restart: %d %v", code, out)
	}
	close(f.block)
	select {
	case c := <-done:
		if c != 200 {
			t.Fatalf("first restart: %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first restart never finished")
	}
	if f.count() != 1 {
		t.Fatalf("restarts %d", f.count())
	}
}

func TestRestartBundledRouter(t *testing.T) {
	withService(t, &fakeService{installed: true}) // must not be used for the wallet's own router
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeBundled
	ctx := context.Background()
	if _, err := s.router.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.router.Status().Launches
	_, st := do(t, h, "GET", "/v1/status", "", "")
	if rr := st["routerRestart"].(map[string]any); rr["kind"] != "bundled" || rr["can"] != true {
		t.Fatalf("status %v", rr)
	}
	code, out := do(t, h, "POST", "/v1/router/restart", "{}", "")
	if code != 200 || out["kind"] != "bundled" {
		t.Fatalf("%d %v", code, out)
	}
	if !s.router.Running() || s.router.Status().Launches != before+1 {
		t.Fatalf("not restarted: running=%v launches %d -> %d", s.router.Running(), before, s.router.Status().Launches)
	}
	if RouterServiceCtl.(*fakeService).count() != 0 {
		t.Fatal("the installer's service was restarted for the wallet's own router")
	}
}

func TestRestartAutoUsesTheBundledRouterOnceItIsTheOneInUse(t *testing.T) {
	f := &fakeService{installed: true}
	withService(t, f)
	s, _ := exitTestServer(t)
	s.Cfg.Transport = ModeAuto
	if in := s.routerRestartFor(ModeAuto, 0); in.Kind != routerService {
		t.Fatalf("auto with nothing running yet: %+v", in)
	}
	if _, err := s.router.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if in := s.routerRestartFor(ModeAuto, 0); in.Kind != routerBundled || !in.Can {
		t.Fatalf("auto with the bundled router up: %+v", in)
	}
}

func TestRestartIsLocalPageOnly(t *testing.T) {
	f := &fakeService{installed: true}
	withService(t, f)
	s, _ := exitTestServer(t)
	h := s.Handler()
	s.Cfg.Transport = ModeExisting
	for _, c := range []struct {
		name, origin, method string
		want                 int
	}{
		{"another program (no token)", noToken, "POST", 403},
		{"another website", "https://evil.example", "POST", 403},
		{"a local page on another port", "http://127.0.0.1:9999", "POST", 403},
		{"GET from the page", pageOrigin, "GET", 405},
	} {
		code, _ := do(t, h, c.method, "/v1/router/restart", "{}", c.origin)
		if code != c.want {
			t.Errorf("%s: %d, want %d", c.name, code, c.want)
		}
	}
	if f.count() != 0 {
		t.Fatal("a request that wasn't the wallet page restarted the router")
	}
	if openPaths["/v1/router/restart"] {
		t.Fatal("restart must not be one of the open (cross-page) paths")
	}
	_ = s
}

func TestRestartButtonWiring(t *testing.T) {
	if !strings.Contains(msgExistingNoRoute, noRouteMarker) {
		t.Fatalf("the no-route message lost the words the page looks for: %q", msgExistingNoRoute)
	}
	if strings.Contains(msgExistingNoRoute, "Restart-Service") {
		t.Fatal("the PowerShell instruction belongs on the page's short fallback line, not in the message")
	}
	if !strings.Contains(msgServiceStopped, notRunningMarker) || strings.Contains(msgServiceStopped, "fetch-session-router") {
		t.Fatalf("the router-stopped message: %q", msgServiceStopped)
	}
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{noRouteMarker, notRunningMarker, "/v1/router/restart", "Restart router", "routerRestart", "restart-router"} {
		if !strings.Contains(string(html), want) {
			t.Errorf("web/index.html is missing %q", want)
		}
	}
}

func TestRestartRefusedForAnAccountTheServiceDoesNotAllow(t *testing.T) {
	f := &deniedService{fakeService{installed: true}}
	old := RouterServiceCtl
	RouterServiceCtl = f
	t.Cleanup(func() { RouterServiceCtl = old })
	s, _ := exitTestServer(t)
	in := s.routerRestartFor(ModeExisting, 0)
	if in.Can || in.Kind != routerService || in.Note != msgRestartDenied {
		t.Fatalf("not-allowed account: %+v", in)
	}
	if f.count() != 0 {
		t.Fatal("restarted anyway")
	}
}

// On Windows a stopped Rusty service must not produce Linux install instructions.
func TestStoppedServiceSaysSoNotFetchScript(t *testing.T) {
	old := RouterServiceCtl
	RouterServiceCtl = &fakeService{installed: true}
	defer func() { RouterServiceCtl = old }()
	s := NewServer(Config{DataDir: t.TempDir(), Listen: "127.0.0.1:0", Transport: ModeBundled, Demo: true,
		SessionRouter: &RouterConfig{Binary: "/no/such/session-router"}})
	_, err := s.router.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), notRunningMarker) || strings.Contains(err.Error(), "fetch-session-router") {
		t.Fatalf("got %v", err)
	}
	RouterServiceCtl = nil
	s2 := NewServer(Config{DataDir: t.TempDir(), Listen: "127.0.0.1:0", Transport: ModeBundled, Demo: true,
		SessionRouter: &RouterConfig{Binary: "/no/such/session-router"}})
	if _, err := s2.router.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), "fetch-session-router") {
		t.Fatalf("without the service the old text should stay: %v", err)
	}
}

// With Rusty's service installed, "no router answering" is the service-stopped text
// (the one the UI pairs with Restart router); without it, the generic Linux text.
func TestNoExistingMsgFollowsService(t *testing.T) {
	withService(t, &fakeService{installed: true})
	if got := noExistingMsg(); got != msgServiceStopped || !strings.Contains(got, notRunningMarker) {
		t.Fatalf("installed: %q", got)
	}
	withService(t, &fakeService{installed: false})
	if got := noExistingMsg(); got != msgNoExisting {
		t.Fatalf("not installed: %q", got)
	}
}
