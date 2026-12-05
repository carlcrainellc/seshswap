package wallet

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

// Who may open the wallet page.
//
// The page carries this launch's API token, so anyone who could fetch "/" could
// read the token and call the API. On a computer with several Windows accounts
// (or an RDP server) that includes the other accounts: 127.0.0.1 is shared. So
// "/" now serves the page only to a browser that holds a session cookie, and the
// cookie is handed out only to someone who knows the launch secret.
//
// The launch secret is written to a file in the data directory, which only this
// user can read (launch-secret). The program that opens the browser puts it in
// the URL after the "#". A fragment is never sent over the network, so the page's
// own script reads it and trades it at POST /session for an HttpOnly,
// SameSite=Strict cookie. Each secret works once: a new one is written
// straight after it is used.
const (
	sessionCookie  = "seshswap_session"
	launchFileName = "launch-secret"
)

type sessions struct {
	mu     sync.Mutex
	secret string          // current one-time launch secret (hex)
	ids    map[string]bool // live session cookie values
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// newServerHook lets tests find the server behind a bare http.Handler.
var newServerHook func(*Server)

func (s *Server) initSessions() {
	if newServerHook != nil {
		newServerHook(s)
	}
	s.sess.secret = randHex(32)
	s.sess.ids = map[string]bool{}
}

// LaunchSecret is the current one-time secret. Tests use it; the launcher reads
// the launch-secret file instead.
func (s *Server) LaunchSecret() string {
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	return s.sess.secret
}

// WriteLaunchFile writes the current secret where only this user can read it.
func (s *Server) WriteLaunchFile() error {
	if s.Cfg.DataDir == "" {
		return nil
	}
	if err := os.MkdirAll(s.Cfg.DataDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Cfg.DataDir, launchFileName), []byte(s.LaunchSecret()+"\n"), 0o600)
}

// ReadLaunchSecret is what the launcher uses to build the URL it opens.
func ReadLaunchSecret(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, launchFileName))
	if err != nil {
		return ""
	}
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return string(b)
}

// cookieName: browsers share cookies between ports on 127.0.0.1, so two wallets (this
// account's second one, or another account's) would overwrite each other's cookie
// and keep signing each other out. The port is part of the name.
func (s *Server) cookieName() string {
	if _, port, err := net.SplitHostPort(s.Cfg.Listen); err == nil && port != "" {
		return sessionCookie + "_" + port
	}
	return sessionCookie
}

func (s *Server) hasSession(r *http.Request) bool {
	c, err := r.Cookie(s.cookieName())
	if err != nil || c.Value == "" {
		return false
	}
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	return s.sess.ids[c.Value]
}

// startSession is POST /session {"secret": "..."}: a good secret gets a cookie.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	var in struct {
		Secret string `json:"secret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.sess.mu.Lock()
	ok := in.Secret != "" && subtle.ConstantTimeCompare([]byte(in.Secret), []byte(s.sess.secret)) == 1
	var id string
	if ok {
		id = randHex(32)
		s.sess.ids[id] = true
		s.sess.secret = randHex(32) // one use
	}
	s.sess.mu.Unlock()
	if !ok {
		http.Error(w, "this link has been used or is not for this wallet; open SeshSwap from the Start menu (or run `seshswap open`)", http.StatusForbidden)
		return
	}
	if err := s.WriteLaunchFile(); err != nil {
		s.logf("launch secret: %v", err)
	}
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// signInHTML is what "/" serves to a browser without a session. It holds no token.
const signInHTML = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>SeshSwap Testnet</title>
<style>body{font:16px system-ui,sans-serif;background:#0B0F14;color:#E6EDF3;max-width:34em;margin:4em auto;padding:0 1em;line-height:1.5}code{background:#19222C;padding:.1em .4em;border-radius:4px}</style></head>
<body><h1>SeshSwap Testnet</h1><p id="m">Opening your wallet…</p>
<script>
(async function () {
  var m = document.getElementById("m");
  var h = (location.hash || "").replace(/^#/, "");
  history.replaceState(null, "", location.pathname);
  if (!h) { m.innerHTML = "This page is private to the Windows or Linux account that started SeshSwap. Open it from the <b>Start menu</b> shortcut, or run <code>seshswap open</code>."; return; }
  try {
    var r = await fetch("/session", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ secret: h }) });
    if (r.status === 204) { location.replace("/"); return; }
    m.textContent = "That link has already been used. Open SeshSwap again from the Start menu (or run seshswap open).";
  } catch (e) { m.textContent = "Couldn't reach SeshSwap: " + e; }
})();
</script></body></html>`
