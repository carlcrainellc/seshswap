package wallet

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func get(h http.Handler, path string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPageHasNoTokenWithoutSession(t *testing.T) {
	s, h := newTestServer(t)
	w := get(h, "/", nil)
	if w.Code != 200 {
		t.Fatalf("status %d (the launcher polls / and needs a 200)", w.Code)
	}
	b := w.Body.String()
	if strings.Contains(b, s.token) || strings.Contains(b, "wallet-token") {
		t.Fatal("the page served to a browser with no session carries the API token")
	}
	// What another Windows user would do: fetch the page, take the token, call the API.
	if strings.Contains(b, s.LaunchSecret()) {
		t.Fatal("the launch secret is in the page")
	}
	code, _ := do(t, h, "GET", "/v1/status", "", noToken)
	if code != 403 {
		t.Fatalf("API without token: %d", code)
	}
}

func TestSignInOnceThenPageHasToken(t *testing.T) {
	s, h := newTestServer(t)
	secret := s.LaunchSecret()
	c := signIn(t, h, secret)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatalf("cookie must be HttpOnly, SameSite=Strict, Path=/: %+v", c)
	}
	w := get(h, "/", c)
	if !strings.Contains(w.Body.String(), `name="wallet-token" content="`+s.token+`"`) {
		t.Fatal("signed-in page lacks the token")
	}
	// one use: the same secret again is refused, and a new one is in place
	r := httptest.NewRequest("POST", "/session", strings.NewReader(`{"secret":"`+secret+`"}`))
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r)
	if w2.Code != 403 {
		t.Fatalf("reused secret: %d", w2.Code)
	}
	if s.LaunchSecret() == secret {
		t.Fatal("secret was not rotated")
	}
}

func TestSessionRefusals(t *testing.T) {
	_, h := newTestServer(t)
	for _, body := range []string{``, `{}`, `{"secret":""}`, `{"secret":"nope"}`, `not json`} {
		r := httptest.NewRequest("POST", "/session", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == 204 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("body %q got a session", body)
		}
	}
	if w := get(h, "/session", nil); w.Code != 405 {
		t.Fatalf("GET /session: %d", w.Code)
	}
	if w := get(h, "/", &http.Cookie{Name: sessionCookie + "_7676", Value: "guess"}); strings.Contains(w.Body.String(), "wallet-token") {
		t.Fatal("a made-up cookie got the page")
	}
	// a page on another site can't start one either
	r := httptest.NewRequest("POST", "/session", strings.NewReader(`{"secret":"x"}`))
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("foreign origin: %d", w.Code)
	}
}

func TestLaunchFileIsPrivateAndRotates(t *testing.T) {
	s, h := newTestServer(t)
	if err := s.WriteLaunchFile(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.Cfg.DataDir, launchFileName)
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("launch file: %v %v", fi, err)
	}
	first := ReadLaunchSecret(s.Cfg.DataDir)
	if first == "" || first != s.LaunchSecret() {
		t.Fatal("file does not hold the current secret")
	}
	signIn(t, h, first)
	if next := ReadLaunchSecret(s.Cfg.DataDir); next == first || next != s.LaunchSecret() {
		t.Fatal("file was not rewritten after use")
	}
}

func TestCookieNameIncludesPort(t *testing.T) {
	a := &Server{Cfg: Config{Listen: "127.0.0.1:7676"}}
	b := &Server{Cfg: Config{Listen: "127.0.0.1:7677"}}
	if a.cookieName() == b.cookieName() {
		t.Fatalf("two wallets on one host share a cookie name: %q", a.cookieName())
	}
}
