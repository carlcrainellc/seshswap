package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func fakeNode(t *testing.T, name string, up *atomic.Bool) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			http.Error(w, "down", 500)
			return
		}
		if r.URL.Path == "/json_rpc" {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"0","result":{"nettype":"stagenet","synchronized":true,"height":100}}`)
			return
		}
		_, _ = io.WriteString(w, name)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestNodeSwitchFailsOverAndBack(t *testing.T) {
	var aUp, bUp atomic.Bool
	aUp.Store(true)
	bUp.Store(true)
	a, b := fakeNode(t, "A", &aUp), fakeNode(t, "B", &bUp)
	ns := newNodeSwitch([]string{a.URL, b.URL}, "stagenet", a.URL, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	purl, err := ns.start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	get := func() string {
		resp, err := http.Get(purl + "/get_height")
		if err != nil {
			return "ERR"
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			return "HTTP"
		}
		return string(b)
	}
	if g := get(); g != "A" {
		t.Fatalf("first node: %q", g)
	}
	aUp.Store(false)
	ns.step(ctx) // one failure: stays
	if ns.current() != a.URL {
		t.Fatal("switched after one failure")
	}
	ns.step(ctx) // second failure: moves on
	if g := get(); g != "B" {
		t.Fatalf("after failover: %q", g)
	}
	if in := ns.Info(); !in.OK || in.Tried != 2 {
		t.Fatalf("info %+v", in)
	}
	bUp.Store(false)
	ns.step(ctx)
	ns.step(ctx)
	in := ns.Info()
	if in.OK || in.Detail == "" {
		t.Fatalf("none answers, info %+v", in)
	}
	aUp.Store(true)
	ns.step(ctx)
	ns.step(ctx)
	if g := get(); g != "A" {
		t.Fatalf("recovered: %q", g)
	}
	if !ns.Info().OK {
		t.Fatal("not OK after recovery")
	}
}

func TestNodeSwitchSuspectKicksRound(t *testing.T) {
	ns := newNodeSwitch([]string{"http://127.0.0.1:1"}, "stagenet", "http://127.0.0.1:1", true)
	ns.check = func(ctx context.Context, node string) error { return context.DeadlineExceeded }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ns.run(ctx, time.Hour)
	for i := 0; i < 3; i++ {
		ns.suspect()
		time.Sleep(50 * time.Millisecond)
	}
	if ns.Info().OK {
		t.Fatal("still OK after failed rounds")
	}
}
