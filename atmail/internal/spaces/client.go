// Package spaces is the Atmail read client for Spaces: listWriters,
// getRecord, getRepo, listRepoOps, and getBlob, each signed with a space
// credential and, where the protocol provides one, verified against a MAC.
//
// It follows the TypeScript SDK's SpacesNetwork. The protocol pieces live in
// the subpackages: kem, mac, httpsig, token, star, and verify. Identity and
// declaration lookups come from package identity, and every request goes
// through a safehttp client.
package spaces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/identity"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/httpsig"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/kem"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/token"
)

// Limits (design §11).
const (
	DefaultMaxJSON  = 8 << 20
	DefaultMaxSTAR  = 32 << 20
	DefaultPageSize = 100
	MaxPages        = 1000
	MaxOps          = 100_000
)

// Errors (design §12).
var (
	// ErrResponseLimit: a response body is over its bound.
	ErrResponseLimit = errors.New("spaces: response over its size limit")
	// ErrPaginationLimit: a listRepoOps pass exceeded its page or op limit,
	// or a cursor repeated.
	ErrPaginationLimit = errors.New("spaces: pagination limit")
	// ErrRepoHistoryUnavailable: the ops do not lead from the baseline to the
	// current commit. Fetch a new snapshot with GetRepo.
	ErrRepoHistoryUnavailable = errors.New("spaces: repo history unavailable")
	// ErrMalformed: a response does not have the shape its Lexicon defines.
	ErrMalformed = errors.New("spaces: malformed response")
)

// RPCError is a non-2xx XRPC response: the RpcError of design §12.
type RPCError struct {
	Status  int
	Code    string // The XRPC error name, such as RecordNotFound.
	Message string
	// RetryAfter is the Retry-After delay, or zero.
	RetryAfter time.Duration
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("spaces: HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// Grant is a space credential and the key its cnf.kid names.
type Grant struct {
	Credential string
	Key        *atcrypto.PrivateKeyP256
}

// Granter issues grants. M2 implements it with the account session:
// getDelegationToken, then authorizeSpaceSync with a fresh key.
type Granter interface {
	Grant(ctx context.Context, space syntax.SpaceRef) (Grant, error)
}

// Config sets up a Client.
type Config struct {
	// HTTP is the client for every request. Use a safehttp client.
	HTTP *http.Client
	// Identity resolves hosts and KEM keys.
	Identity *identity.Resolver
	// Granter issues space credentials.
	Granter Granter
	// MaxJSON and MaxSTAR bound response bodies. Zero means the defaults.
	MaxJSON, MaxSTAR int64
	// PageSize is the listRepoOps page limit. Zero means DefaultPageSize.
	PageSize int
	// UserAgent is sent on every request when set.
	UserAgent string
	// Now replaces time.Now, for tests.
	Now func() time.Time
}

// Client reads Spaces repos.
type Client struct {
	cfg Config

	mu     sync.Mutex
	grants map[syntax.SpaceRef]heldGrant
}

type heldGrant struct {
	grant Grant
	cred  *token.Credential
}

// New returns a Client.
func New(cfg Config) (*Client, error) {
	if cfg.HTTP == nil || cfg.Identity == nil || cfg.Granter == nil {
		return nil, errors.New("spaces: Config needs HTTP, Identity, and Granter")
	}
	if cfg.MaxJSON == 0 {
		cfg.MaxJSON = DefaultMaxJSON
	}
	if cfg.MaxSTAR == 0 {
		cfg.MaxSTAR = DefaultMaxSTAR
	}
	if cfg.PageSize == 0 {
		cfg.PageSize = DefaultPageSize
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Client{cfg: cfg, grants: map[syntax.SpaceRef]heldGrant{}}, nil
}

// grant returns a usable grant for space, from the cache while it has more
// than token.ReuseMargin left.
func (c *Client) grant(ctx context.Context, space syntax.SpaceRef) (Grant, error) {
	c.mu.Lock()
	held, ok := c.grants[space]
	c.mu.Unlock()
	if ok && held.cred.Reusable(c.cfg.Now()) {
		return held.grant, nil
	}
	g, err := c.cfg.Granter.Grant(ctx, space)
	if err != nil {
		return Grant{}, fmt.Errorf("spaces: grant for %s: %w", space, err)
	}
	if g.Key == nil {
		return Grant{}, errors.New("spaces: grant has no key")
	}
	cred, err := token.ParseCredential(g.Credential)
	if err != nil {
		return Grant{}, fmt.Errorf("spaces: grant for %s: %w", space, err)
	}
	pub, err := g.Key.PublicKey()
	if err != nil {
		return Grant{}, err
	}
	if cred.KeyID != pub.DIDKey() {
		return Grant{}, fmt.Errorf("spaces: credential is bound to %s, not the grant's key", cred.KeyID)
	}
	c.mu.Lock()
	c.grants[space] = heldGrant{grant: g, cred: cred}
	c.mu.Unlock()
	return g, nil
}

func (c *Client) dropGrant(space syntax.SpaceRef) {
	c.mu.Lock()
	delete(c.grants, space)
	c.mu.Unlock()
}

// response is a 2xx response, with the encapsulation its MAC was requested
// under.
type response struct {
	*http.Response
	mac mac.Params
}

// do sends a signed read. repo is empty for listWriters, which goes to the
// space authority; other calls go to the writer's PDS. A non-empty profile
// requests a MAC.
func (c *Client) do(ctx context.Context, space syntax.SpaceRef, method string, repo syntax.DID, params url.Values, profile mac.Profile) (*response, error) {
	audience := space.SpaceAuthority()
	if repo != "" {
		audience = repo
	}
	id, err := c.cfg.Identity.Lookup(ctx, audience)
	if err != nil {
		return nil, err
	}
	pds, err := id.PDS()
	if err != nil {
		return nil, err
	}
	g, err := c.grant(ctx, space)
	if err != nil {
		return nil, err
	}
	h, err := httpsig.Headers(g.Credential, audience.String(), g.Key)
	if err != nil {
		return nil, err
	}
	var macParams mac.Params
	if profile != "" {
		kemKey, err := id.KEMKey()
		if err != nil {
			return nil, err
		}
		enc, err := kem.Encapsulate(kemKey)
		if err != nil {
			return nil, err
		}
		req, err := mac.Request(profile, enc.KeyShare)
		if err != nil {
			return nil, err
		}
		h.Set("accept-signature", req)
		macParams = mac.Params{KeyShare: enc.KeyShare, SharedSecret: enc.SharedSecret}
	}

	u, err := url.Parse(pds)
	if err != nil {
		return nil, err
	}
	q := url.Values{"space": {space.String()}}
	if repo != "" {
		q.Set("repo", repo.String())
	}
	for k, v := range params {
		q[k] = v
	}
	u.Path, u.RawPath, u.RawQuery = "/xrpc/"+method, "", q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range h {
		req.Header[k] = v
	}
	if c.cfg.UserAgent != "" {
		req.Header.Set("User-Agent", c.cfg.UserAgent)
	}
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("spaces: %s: %w", method, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer func() { _ = resp.Body.Close() }()
		rerr := c.rpcError(resp)
		if rerr.Code == "JwtExpired" || rerr.Code == "CredentialRevoked" {
			c.dropGrant(space)
		}
		return nil, rerr
	}
	macParams.Header = resp.Header
	return &response{Response: resp, mac: macParams}, nil
}

func (c *Client) rpcError(resp *http.Response) *RPCError {
	e := &RPCError{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"), c.cfg.Now())}
	body, err := readBounded(resp, c.cfg.MaxJSON)
	if err == nil {
		var xe struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &xe) == nil {
			e.Code, e.Message = xe.Error, xe.Message
		}
	}
	return e
}

// retryAfter reads Retry-After as seconds or an HTTP date.
func retryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseUint(v, 10, 32); err == nil {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// readBounded reads a body of at most limit bytes. A Content-Length over the
// limit fails before reading.
func readBounded(resp *http.Response, limit int64) ([]byte, error) {
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("%w: content-length %d over %d", ErrResponseLimit, resp.ContentLength, limit)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: over %d bytes", ErrResponseLimit, limit)
	}
	return b, nil
}
