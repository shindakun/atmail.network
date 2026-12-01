package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/internal/db"
)

// fakeAuth signs in one user, alice, with a fixed secret.
type fakeAuth struct {
	mu       sync.Mutex
	secret   []byte
	alice    *Profile
	ready    *Profile
	loggedIn bool
	logouts  int
	setups   int
	meta     any
}

func (f *fakeAuth) Start(_ context.Context, identifier string) (string, error) {
	if identifier == "nobody.test" {
		return "", errors.New("no such account")
	}
	return "https://pds.test/oauth/authorize?request_uri=x", nil
}

func (f *fakeAuth) Finish(_ context.Context, q url.Values) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if q.Get("code") != "good" {
		return nil, errors.New("bad code")
	}
	f.loggedIn = true
	return f.secret, nil
}

func (f *fakeAuth) Profile(_ context.Context, secret []byte) (*Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.loggedIn || string(secret) != string(f.secret) {
		return nil, nil
	}
	return f.alice, nil
}

func (f *fakeAuth) Logout(context.Context, []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logouts++
	f.loggedIn = false
	return nil
}

func (f *fakeAuth) Setup(context.Context, *Profile) (*Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setups++
	f.alice = f.ready
	return f.ready, nil
}

func (f *fakeAuth) Resolve(_ context.Context, id string) (syntax.DID, error) {
	switch id {
	case "bob.test", "did:web:bob.test":
		return "did:web:bob.test", nil
	case "alice.test":
		return "did:web:alice.test", nil
	}
	return "", errors.New("unknown")
}

func (f *fakeAuth) ClientMetadata() any { return f.meta }
func (f *fakeAuth) JWKS() any           { return f.meta }

type oauthEnv struct {
	srv  *Server
	http *httptest.Server
	auth *fakeAuth
	mail *fakeMail
	host string
	orig string
}

func oauthSetup(t *testing.T, origin string, setup bool) *oauthEnv {
	t.Helper()
	database, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	u, _ := url.Parse(origin)
	mail := &fakeMail{cp: checkpoint(t)}
	account := Account{ID: "k7q2", Name: "alice.test", DID: "did:web:alice.test", Handle: "alice.test"}
	_ = database.PutAccount(context.Background(), db.Account{ID: account.ID, DID: syntax.DID(account.DID), Mode: db.AccountOAuth})
	ready := &Profile{Account: account, Mail: mail}
	pending := ready
	if setup {
		a := account
		a.Setup = true
		pending = &Profile{Account: a, Mail: mail}
	}
	fa := &fakeAuth{secret: []byte(strings.Repeat("s", 32)), alice: pending, ready: ready}
	srv := New(Config{Origin: u, UI: t.TempDir(), DB: database, Auth: fa}, "inst")
	srv.SetReady(nil)
	h := httptest.NewServer(srv)
	t.Cleanup(h.Close)
	t.Cleanup(srv.Wait)
	return &oauthEnv{srv: srv, http: h, auth: fa, mail: mail, host: u.Host, orig: u.Scheme + "://" + u.Host}
}

func (e *oauthEnv) cookie() string {
	return e.srv.cookieName() + "=" + base64.RawURLEncoding.EncodeToString(e.auth.secret)
}

// oauthReply is a response without its body.
type oauthReply struct {
	StatusCode int
	Header     http.Header
	cookies    []*http.Cookie
}

func (r oauthReply) Cookies() []*http.Cookie { return r.cookies }

// do sends a request without following redirects.
func (e *oauthEnv) do(t *testing.T, method, path, body string, signedIn bool) (oauthReply, string) {
	t.Helper()
	req, _ := http.NewRequest(method, e.http.URL+path, strings.NewReader(body))
	req.Host = e.host
	req.Header.Set("Origin", e.orig)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if signedIn {
		req.Header.Set("Cookie", e.cookie())
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return oauthReply{StatusCode: resp.StatusCode, Header: resp.Header, cookies: resp.Cookies()}, string(b)
}

func TestOAuthSignIn(t *testing.T) {
	e := oauthSetup(t, "http://127.0.0.1:4173", false)
	_, b := e.do(t, "GET", "/api/bootstrap", "", false)
	if !strings.Contains(b, `"auth":"oauth"`) || !strings.Contains(b, `"accounts":[]`) {
		t.Fatalf("signed-out bootstrap %s", b)
	}
	for body, want := range map[string]int{`{}`: 400, `{"identifier":"  "}`: 400, `{"identifier":"nobody.test"}`: 400, `{"identifier":"alice.test"}`: 200} {
		if r, b := e.do(t, "POST", "/auth/login", body, false); r.StatusCode != want {
			t.Errorf("login %s: %d %s", body, r.StatusCode, b)
		}
	}
	if r, _ := e.do(t, "GET", "/api/accounts/k7q2/mail", "", false); r.StatusCode != 401 {
		t.Fatalf("API before sign-in: %d", r.StatusCode)
	}
	r, _ := e.do(t, "GET", "/auth/callback?code=bad", "", false)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/?signin=failed" || len(r.Cookies()) != 0 {
		t.Fatalf("failed callback: %d %s %v", r.StatusCode, r.Header.Get("Location"), r.Cookies())
	}
	r, _ = e.do(t, "GET", "/auth/callback?code=good", "", false)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/" || len(r.Cookies()) != 1 {
		t.Fatalf("callback: %d %v", r.StatusCode, r.Cookies())
	}
	c := r.Cookies()[0]
	if c.Name != "atmaild" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure || c.MaxAge != int(SessionLifetime.Seconds()) {
		t.Fatalf("cookie %+v", c)
	}
	_, b = e.do(t, "GET", "/api/bootstrap", "", true)
	var boot struct{ Accounts []Account }
	_ = json.Unmarshal([]byte(b), &boot)
	if len(boot.Accounts) != 1 || boot.Accounts[0].ID != "k7q2" || boot.Accounts[0].Handle != "alice.test" {
		t.Fatalf("signed-in bootstrap %s", b)
	}
	if r, _ := e.do(t, "GET", "/api/accounts/k7q2/mail", "", true); r.StatusCode != 200 {
		t.Fatalf("own mail: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/accounts/other/mail", "", true); r.StatusCode != 404 {
		t.Fatalf("another account: %d", r.StatusCode)
	}
	r, _ = e.do(t, "POST", "/auth/logout", "{}", true)
	if r.StatusCode != 200 || e.auth.logouts != 1 || len(r.Cookies()) != 1 || r.Cookies()[0].MaxAge >= 0 {
		t.Fatalf("logout: %d, %d logouts, %v", r.StatusCode, e.auth.logouts, r.Cookies())
	}
	if r, _ := e.do(t, "GET", "/api/accounts/k7q2/mail", "", true); r.StatusCode != 401 {
		t.Fatalf("API after logout: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/oauth/client-metadata.json", "", false); r.StatusCode != 404 {
		t.Fatalf("loopback client metadata: %d", r.StatusCode)
	}
}

func TestOAuthSetup(t *testing.T) {
	e := oauthSetup(t, "http://127.0.0.1:4173", true)
	e.auth.loggedIn = true
	if r, b := e.do(t, "GET", "/api/accounts/k7q2/mail", "", true); r.StatusCode != 409 {
		t.Fatalf("mail before setup: %d %s", r.StatusCode, b)
	}
	r, b := e.do(t, "POST", "/api/accounts/k7q2/setup", "{}", true)
	if r.StatusCode != 200 || e.auth.setups != 1 || strings.Contains(b, `"setup":true`) {
		t.Fatalf("setup: %d %s, %d setups", r.StatusCode, b, e.auth.setups)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/k7q2/setup", "{}", true); r.StatusCode != 200 || e.auth.setups != 1 {
		t.Fatalf("second setup ran again: %d setups", e.auth.setups)
	}
	if r, _ := e.do(t, "GET", "/api/accounts/k7q2/mail", "", true); r.StatusCode != 200 {
		t.Fatalf("mail after setup: %d", r.StatusCode)
	}
}

func TestOAuthSendResolvesRecipients(t *testing.T) {
	e := oauthSetup(t, "http://127.0.0.1:4173", false)
	e.auth.loggedIn = true
	send := func(id string, to ...string) int {
		b, _ := json.Marshal(map[string]any{"id": id, "to": to, "subject": "Hi", "text": "x"})
		r, _ := e.do(t, "POST", "/api/accounts/k7q2/send", string(b), true)
		return r.StatusCode
	}
	if c := send("1d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", "alice.test"); c != 400 {
		t.Fatalf("to self: %d", c)
	}
	if c := send("1d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", "zed.test"); c != 400 {
		t.Fatalf("unknown: %d", c)
	}
	if c := send("1d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", "bob.test", "did:web:bob.test"); c != 400 {
		t.Fatalf("same person twice: %d", c)
	}
	id := "2d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f"
	if c := send(id, "bob.test"); c != 202 {
		t.Fatalf("send: %d", c)
	}
	// The DID form of the same recipient is the same job.
	if c := send(id, "did:web:bob.test"); c != 202 {
		t.Fatalf("same job by DID: %d", c)
	}
	e.srv.Wait()
	e.mail.mu.Lock()
	defer e.mail.mu.Unlock()
	if len(e.mail.sends) != 1 || e.mail.sends[0].To[0] != "did:web:bob.test" {
		t.Fatalf("sends %+v", e.mail.sends)
	}
}

func TestOAuthHTTPSOrigin(t *testing.T) {
	e := oauthSetup(t, "https://mail.example", false)
	e.auth.meta = map[string]string{"client_id": "https://mail.example/oauth/client-metadata.json"}
	if r, b := e.do(t, "GET", "/oauth/client-metadata.json", "", false); r.StatusCode != 200 || !strings.Contains(b, "client_id") {
		t.Fatalf("client metadata: %d %s", r.StatusCode, b)
	}
	r, _ := e.do(t, "GET", "/auth/callback?code=good", "", false)
	if c := r.Cookies(); len(c) != 1 || c[0].Name != "__Host-atmaild" || !c[0].Secure {
		t.Fatalf("cookie %v", c)
	}
	req, _ := http.NewRequest("GET", e.http.URL+"/api/bootstrap", nil)
	req.Host = "127.0.0.1:4173"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("localhost host on an https origin: %d", resp.StatusCode)
	}
}
