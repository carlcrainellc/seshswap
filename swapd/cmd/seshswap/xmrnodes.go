package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/wallet"
)

// nodeSwitch is a small Monero node proxy on 127.0.0.1. monero-wallet-rpc and the
// swap engine both talk to it, and it forwards to one node from the list.
//
// Before this, the node was chosen once at start. On 1 Dec 2026 every default
// stagenet node failed for about 25 minutes, the wallet kept the dead one, and a
// swap sat at a frozen confirmation count with no message. Now a health check runs
// every 20 seconds; after two failed checks (or a failed request) the switch moves
// to the first healthy node in list order, and the page says plainly when none
// answers.
type nodeSwitch struct {
	nodes   []string
	nettype string
	check   func(ctx context.Context, node string) error // nil: getInfoCheck

	mu      sync.Mutex
	cur     string // node in use ("" = none healthy yet)
	ok      bool
	fails   int
	kick    chan struct{}
	lastErr string
}

func newNodeSwitch(nodes []string, nettype, first string, firstOK bool) *nodeSwitch {
	n := &nodeSwitch{nodes: nodes, nettype: nettype, cur: first, ok: firstOK, kick: make(chan struct{}, 1)}
	if !firstOK {
		n.lastErr = "no node answered at start"
	}
	return n
}

func (n *nodeSwitch) current() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cur
}

// Info is what /v1/status shows.
func (n *nodeSwitch) Info() wallet.MoneroNodeInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	in := wallet.MoneroNodeInfo{OK: n.ok, Tried: len(n.nodes)}
	if u, err := url.Parse(n.cur); err == nil {
		in.Node = u.Host
	}
	if !n.ok {
		in.Detail = wallet.MsgNoMoneroNode
	}
	return in
}

func (n *nodeSwitch) health(ctx context.Context, node string) error {
	if n.check != nil {
		return n.check(ctx, node)
	}
	_, err := pickDaemon(ctx, []string{node}, n.nettype)
	return err
}

// step runs one health round: check the node in use, and after two failures pick
// the first healthy node on the list.
func (n *nodeSwitch) step(ctx context.Context) {
	cur := n.current()
	if cur != "" {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := n.health(cctx, cur)
		cancel()
		n.mu.Lock()
		if err == nil {
			n.fails, n.ok, n.lastErr = 0, true, ""
			n.mu.Unlock()
			return
		}
		n.fails++
		n.lastErr = err.Error()
		fails := n.fails
		n.mu.Unlock()
		if fails < 2 {
			return
		}
	}
	for _, node := range n.nodes {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := n.health(cctx, node)
		cancel()
		if err == nil {
			n.mu.Lock()
			if node != n.cur {
				log.Printf("Monero: switching node to %s (%s)", hostOf(node), oneLineErr(n.lastErr))
			}
			n.cur, n.ok, n.fails, n.lastErr = node, true, 0, ""
			n.mu.Unlock()
			return
		}
	}
	n.mu.Lock()
	if n.ok {
		log.Printf("Monero: no node on the list answers (%d tried); retrying every 20 s", len(n.nodes))
	}
	n.ok = false
	n.mu.Unlock()
}

// suspect asks for a health round soon (a forwarded request failed).
func (n *nodeSwitch) suspect() {
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

func (n *nodeSwitch) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-n.kick:
		}
		n.step(ctx)
	}
}

// handler forwards every request (JSON-RPC and the binary .bin calls) to the node in use.
func (n *nodeSwitch) handler() http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			u, err := url.Parse(n.current())
			if err != nil || u.Host == "" {
				u = &url.URL{Scheme: "http", Host: "127.0.0.1:1"} // nothing healthy: fail fast
			}
			pr.SetURL(u)
			pr.Out.Host = u.Host
		},
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			ResponseHeaderTimeout: 60 * time.Second,
			MaxIdleConnsPerHost:   4,
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if !errors.Is(err, context.Canceled) {
				n.suspect()
			}
			http.Error(w, "Monero node unreachable", http.StatusBadGateway)
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 500 {
				n.suspect()
			}
			return nil
		},
	}
}

// start listens on 127.0.0.1 (a free port) and returns the URL to give
// monero-wallet-rpc and the engine.
func (n *nodeSwitch) start(ctx context.Context) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: n.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	go func() { <-ctx.Done(); _ = srv.Close() }()
	go n.run(ctx, 20*time.Second)
	return "http://" + ln.Addr().String(), nil
}

func hostOf(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return u.Host
	}
	return s
}

func oneLineErr(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}
