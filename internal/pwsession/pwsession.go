// Package pwsession is an atmail.Session that logs in with a password, for
// tests and the e2e tools. Production sessions use OAuth (milestone M4).
package pwsession

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Session is a logged-in password session.
type Session struct {
	pds  *url.URL
	http *http.Client
	did  syntax.DID

	// Extra headers go on every request Do sends. The e2e suite uses
	// x-atmail-client to route faults to one account.
	Extra http.Header

	mu              sync.Mutex
	access, refresh string
}

type tokens struct {
	DID     string `json:"did"`
	Access  string `json:"accessJwt"`
	Refresh string `json:"refreshJwt"`
}

// Login creates a session on pds for identifier (a handle or DID).
func Login(ctx context.Context, client *http.Client, pds, identifier, password string) (*Session, error) {
	u, err := url.Parse(pds)
	if err != nil {
		return nil, err
	}
	s := &Session{pds: u, http: client}
	body, _ := json.Marshal(map[string]string{"identifier": identifier, "password": password})
	var t tokens
	if err := s.call(ctx, "com.atproto.server.createSession", "", body, &t); err != nil {
		return nil, err
	}
	if s.did, err = syntax.ParseDID(t.DID); err != nil {
		return nil, err
	}
	s.access, s.refresh = t.Access, t.Refresh
	return s, nil
}

func (s *Session) call(ctx context.Context, method, bearer string, body []byte, out any) error {
	u := *s.pds
	u.Path = "/xrpc/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("pwsession: %s: HTTP %d %s", method, resp.StatusCode, data)
	}
	return json.Unmarshal(data, out)
}

// DID is the account.
func (s *Session) DID() syntax.DID { return s.did }

// Do sends req to the PDS with the access token. It refreshes the tokens
// once when the PDS reports ExpiredToken.
func (s *Session) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}
	resp, err := s.send(req, body)
	if err != nil || (resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnauthorized) {
		return resp, err
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	var xe struct{ Error string }
	_ = json.Unmarshal(data, &xe)
	if xe.Error != "ExpiredToken" {
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp, nil
	}
	s.mu.Lock()
	refresh := s.refresh
	s.mu.Unlock()
	var t tokens
	if err := s.call(req.Context(), "com.atproto.server.refreshSession", refresh, nil, &t); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.access, s.refresh = t.Access, t.Refresh
	s.mu.Unlock()
	return s.send(req, body)
}

func (s *Session) send(req *http.Request, body []byte) (*http.Response, error) {
	out := req.Clone(req.Context())
	u := *s.pds
	u.Path, u.RawQuery = req.URL.Path, req.URL.RawQuery
	out.URL, out.Host = &u, ""
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.ContentLength = int64(len(body))
	for k, v := range s.Extra {
		out.Header[k] = v
	}
	s.mu.Lock()
	out.Header.Set("Authorization", "Bearer "+s.access)
	s.mu.Unlock()
	return s.http.Do(out)
}
