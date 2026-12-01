// Package auth holds atmaild's atproto OAuth client: the session adapter,
// sealed session storage, and browser login (docs/0008-m4-plan.md §4).
package auth

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Scopes are the OAuth scopes atmaild requests (docs/0008-m4-plan.md §4.2).
var Scopes = []string{
	"atproto",
	"repo:network.atmail.declaration",
	"blob:*/*",
	"space:network.atmail.mailbox?action=read&manage=create",
	"space:network.atmail.mailbox?authority=*&collection=network.atmail.delivery&action=read_self&action=create",
	"space:network.atmail.store?collection=*&manage=create",
}

// Session is an atmail.Session on an OAuth session. Each request goes to the
// session's PDS with a DPoP-bound access token.
type Session struct {
	s    *oauth.ClientSession
	http *http.Client
	host *url.URL
}

// NewSession wraps an OAuth session. client sends the PDS requests.
func NewSession(s *oauth.ClientSession, client *http.Client) (*Session, error) {
	host, err := url.Parse(s.Data.HostURL)
	if err != nil || host.Scheme != "https" || host.Host == "" {
		return nil, fmt.Errorf("auth: session host %q is not an https URL", s.Data.HostURL)
	}
	return &Session{s: s, http: client, host: host}, nil
}

// DID is the account DID.
func (s *Session) DID() syntax.DID { return s.s.Data.AccountDID }

// Do sends req to the account's PDS. The path must be /xrpc/{nsid}.
func (s *Session) Do(req *http.Request) (*http.Response, error) {
	nsid, err := syntax.ParseNSID(strings.TrimPrefix(req.URL.Path, "/xrpc/"))
	if err != nil || !strings.HasPrefix(req.URL.Path, "/xrpc/") {
		return nil, fmt.Errorf("auth: path %q is not an XRPC method", req.URL.Path)
	}
	var body io.Reader
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	u := *s.host
	u.Path, u.RawPath, u.RawQuery = req.URL.Path, "", req.URL.RawQuery
	out, err := http.NewRequestWithContext(req.Context(), req.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for k, v := range req.Header {
		if k != "Authorization" && k != "Dpop" {
			out.Header[k] = v
		}
	}
	resp, err := s.s.DoWithAuth(s.http, out, nsid)
	if err != nil {
		// indigo reports a refused refresh only in the error text.
		if strings.Contains(err.Error(), "invalid_grant") {
			return nil, fmt.Errorf("%w: %w", ErrSignedOut, err)
		}
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: %s returned 401", ErrSignedOut, nsid)
	}
	return resp, nil
}

// ErrSignedOut reports a session the PDS no longer accepts. The user must
// sign in again.
var ErrSignedOut = errors.New("auth: signed out")
