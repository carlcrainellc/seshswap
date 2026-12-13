package wallet

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// A "Restart router" control for the wallet's own connection.
//
// What it can restart:
//   - the bundled Session Router the wallet starts itself (Linux, or Bundled/Auto mode);
//   - the Session Router service that SeshSwap-setup installs (Rusty on Windows), when
//     RouterServiceCtl is set by the Windows build and the service is installed.
//
// What it never touches: a Session Router the user runs themselves (a systemd unit, one they
// started by hand). For that it says so plainly.
//
// Only the wallet page can call it: POST, the per-launch token, and the Origin check that guard
// every /v1 call. It is refused while a swap is open, the same rule as connecting an exit.

// RouterService is a Session Router service the installer set up, which the account that
// installed it may restart (other accounts on the PC may not). The Windows build provides it (see cmd/seshswap).
type RouterService interface {
	// Installed says whether the service is there to restart.
	Installed() bool
	// Restart stops and starts it and waits until it answers on rpc ("tcp://host:port" or "host:port").
	Restart(ctx context.Context, rpc string) error
}

// routerServiceAccess is implemented by a RouterService that can tell whether this account
// may control it. Rusty lets only the installing user (and administrators) do so.
type routerServiceAccess interface {
	Allowed() bool
}

// routerServiceState is implemented by a RouterService that can tell whether the service is
// stopped. A stopped router carries no traffic, so starting it can't cut off an open swap.
type routerServiceState interface {
	Stopped() bool
}

// RouterServiceCtl is set by the Windows build; nil elsewhere.
var RouterServiceCtl RouterService

const (
	msgRestartOpenSwap = "Finish your open swap first. Restarting the router would cut it off."
	msgRestartOther    = "SeshSwap can't restart a Session Router you run yourself. Restart it yourself, then try again."
	msgRestartDirect   = "You're on a direct connection, so there's no router to restart."
	msgRestartDone     = "Router restarted. Wait a few seconds, then try again."
	msgRestartBusy     = "The router is already restarting."
	msgRestartDenied   = "Only the Windows account that installed Session Router (Rusty), or an administrator, can restart it. Ask them to restart it, or to allow this account (see C:\\Rusty\\README.txt)."

	// noRouteMarker is the part of msgExistingNoRoute the page looks for to show the button
	// next to that error. A test keeps the two in step.
	noRouteMarker = "can't reach the address it gives out"
	// notRunningMarker is the same for msgServiceStopped.
	notRunningMarker = "isn't running, so there's no private connection"
)

// Router kinds in /v1/status "routerRestart".kind.
const (
	routerBundled = "bundled" // the wallet starts it
	routerService = "service" // the installer's service (Rusty)
	routerOther   = "other"   // the user's own
	routerNone    = "direct"  // Direct connection: no router
)

type routerRestartInfo struct {
	Can     bool   `json:"can"`               // SeshSwap can restart the router in use
	Kind    string `json:"kind"`              //
	Note    string `json:"note,omitempty"`    // why not, in plain words
	Blocked string `json:"blocked,omitempty"` // why not right now (a swap is open)
}

// routerRestartFor decides what "restart" means for mode. Callers hold s.mu when they need openSwaps to be exact.
func (s *Server) routerRestartFor(mode string, openSwaps int) routerRestartInfo {
	var in routerRestartInfo
	switch {
	case mode == ModeDirect:
		return routerRestartInfo{Kind: routerNone, Note: msgRestartDirect}
	case mode == ModeBundled, mode == ModeAuto && s.usingBundled():
		in = routerRestartInfo{Can: true, Kind: routerBundled}
	case RouterServiceCtl != nil && RouterServiceCtl.Installed():
		if a, ok := RouterServiceCtl.(routerServiceAccess); ok && !a.Allowed() {
			return routerRestartInfo{Kind: routerService, Note: msgRestartDenied}
		}
		in = routerRestartInfo{Can: true, Kind: routerService}
		// A stopped service (it runs only while SeshSwap is open, and may have failed to start):
		// let the user start it, even with a swap open, rather than show a disabled button.
		if st, ok := RouterServiceCtl.(routerServiceState); ok && st.Stopped() {
			return in
		}
	default:
		return routerRestartInfo{Kind: routerOther, Note: msgRestartOther}
	}
	if openSwaps > 0 {
		in.Blocked = msgRestartOpenSwap
	}
	return in
}

// usingBundled: the wallet's own router is up or was the last one used.
func (s *Server) usingBundled() bool {
	return (s.router != nil && s.router.Running()) || s.curSource() == SourceBundled
}

// routerRestart is POST /v1/router/restart.
func (s *Server) routerRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "POST")
		return
	}
	s.mu.Lock()
	mode, open := s.mode(), s.openCount()
	s.mu.Unlock()
	in := s.routerRestartFor(mode, open)
	switch {
	case !in.Can:
		writeErr(w, 409, in.Note)
		return
	case in.Blocked != "":
		writeErr(w, 409, in.Blocked)
		return
	}
	if !atomic.CompareAndSwapInt32(&s.restarting, 0, 1) {
		writeErr(w, 409, msgRestartBusy)
		return
	}
	defer atomic.StoreInt32(&s.restarting, 0)

	ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
	defer cancel()
	s.logf("restarting the %s router (asked from the wallet page)", in.Kind)
	// An exit mapped through this router goes away with the restart: put DNS and the lease state back first.
	if s.exitConnSnapshot() != nil {
		s.disconnectExit(ctx, "restarting the router")
	}
	var err error
	switch in.Kind {
	case routerBundled:
		s.stopRouter()
		_, err = s.router.Ensure(ctx)
	case routerService:
		s.mu.Lock()
		rpc := s.Cfg.ExitRouterRPC
		s.mu.Unlock()
		err = RouterServiceCtl.Restart(ctx, rpc)
	}
	if s.http != nil {
		s.http.CloseIdleConnections()
	}
	if s.ext != nil {
		s.ext.reset() // routes and paths are new: forget what failed a moment ago
	}
	if err != nil {
		s.logf("router restart failed: %v", err)
		writeErr(w, 502, "Couldn't restart the router: "+oneLine(err.Error()))
		return
	}
	s.logf("router restarted")
	writeJSON(w, 200, map[string]any{"ok": true, "message": msgRestartDone, "kind": in.Kind})
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
