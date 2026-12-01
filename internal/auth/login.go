package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// LoginConfig sets up a Login.
type LoginConfig struct {
	// Origin is the browser origin. An https origin makes a confidential
	// client with ClientKey; an http://127.0.0.1 origin makes a loopback
	// client (docs/0008-m4-plan.md §4.1).
	Origin *url.URL
	// ClientKey signs client assertions. Production mode needs it.
	ClientKey *atcrypto.PrivateKeyP256
	Store     *Store
	// HTTP sends every request. Use a safehttp client.
	HTTP *http.Client
	// Directory resolves accounts. Nil means a directory on HTTP.
	Directory identity.Directory
}

// Login runs the OAuth client: sign-in, callback, resume, and logout.
type Login struct {
	app    *oauth.ClientApp
	cfg    oauth.ClientConfig
	origin string
	http   *http.Client
}

// NewLogin builds the client for cfg.Origin.
func NewLogin(c LoginConfig) (*Login, error) {
	origin := c.Origin.Scheme + "://" + c.Origin.Host
	var cfg oauth.ClientConfig
	switch {
	case c.Origin.Scheme == "https":
		if c.ClientKey == nil {
			return nil, errors.New("auth: an https origin needs a client key (-client-key)")
		}
		cfg = oauth.NewPublicConfig(origin+"/oauth/client-metadata.json", origin+"/auth/callback", Scopes)
		if err := cfg.SetClientSecret(c.ClientKey, KeyID(c.ClientKey)); err != nil {
			return nil, err
		}
	case c.Origin.Scheme == "http" && c.Origin.Hostname() == "127.0.0.1":
		cfg = oauth.NewLocalhostConfig(origin+"/auth/callback", Scopes)
	default:
		return nil, fmt.Errorf("auth: origin %s must be https, or http://127.0.0.1 for local use", origin)
	}
	cfg.UserAgent = "atmaild"
	app := oauth.NewClientApp(&cfg, c.Store)
	app.Client = c.HTTP
	app.Resolver.Client = c.HTTP
	app.Dir = c.Directory
	if app.Dir == nil {
		app.Dir = &identity.BaseDirectory{HTTPClient: *c.HTTP, PLCURL: identity.DefaultPLCURL}
	}
	return &Login{app: app, cfg: cfg, origin: origin, http: c.HTTP}, nil
}

// Confidential reports production mode.
func (l *Login) Confidential() bool { return l.cfg.IsConfidential() }

// ClientMetadata is the document served at the client ID.
func (l *Login) ClientMetadata() oauth.ClientMetadata {
	m := l.cfg.ClientMetadata()
	jwks := l.origin + "/oauth/jwks.json"
	name := "Atmail"
	m.JWKSURI, m.ClientName, m.ClientURI = &jwks, &name, &l.origin
	return m
}

// JWKS is the public key set served at /oauth/jwks.json.
func (l *Login) JWKS() oauth.JWKS { return l.cfg.PublicJWKS() }

// Start begins a sign-in for a handle, DID, or PDS URL and returns the
// authorization URL to send the browser to.
func (l *Login) Start(ctx context.Context, identifier string) (string, error) {
	return l.app.StartAuthFlow(ctx, strings.TrimSpace(identifier))
}

// Finish completes the callback and stores the session.
func (l *Login) Finish(ctx context.Context, query url.Values) (*oauth.ClientSessionData, error) {
	return l.app.ProcessCallback(ctx, query)
}

// Session resumes a stored session as an atmail.Session.
func (l *Login) Session(ctx context.Context, did syntax.DID, sessionID string) (*Session, error) {
	cs, err := l.app.ResumeSession(ctx, did, sessionID)
	if err != nil {
		return nil, err
	}
	return NewSession(cs, l.http)
}

// Logout revokes and deletes a session.
func (l *Login) Logout(ctx context.Context, did syntax.DID, sessionID string) error {
	return l.app.Logout(ctx, did, sessionID)
}

// KeyID names a client key in the JWKS: the first 16 hex characters of the
// SHA-256 of its public key.
func KeyID(k *atcrypto.PrivateKeyP256) string {
	pub, err := k.PublicKey()
	if err != nil {
		return "atmaild"
	}
	sum := sha256.Sum256(pub.Bytes())
	return hex.EncodeToString(sum[:8])
}

// LoadClientKey reads a P-256 private key in multibase from a file that only
// its owner can read. NewClientKey makes one.
func LoadClientKey(path string) (*atcrypto.PrivateKeyP256, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("auth: %s is readable by group or others; chmod 600 it", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := atcrypto.ParsePrivateMultibase(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("auth: %s: %w", path, err)
	}
	p256, ok := key.(*atcrypto.PrivateKeyP256)
	if !ok {
		return nil, fmt.Errorf("auth: %s holds a %T; atproto OAuth needs P-256", path, key)
	}
	return p256, nil
}

// NewClientKey returns a new client key in multibase.
func NewClientKey() (string, error) {
	k, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		return "", err
	}
	return k.Multibase(), nil
}
