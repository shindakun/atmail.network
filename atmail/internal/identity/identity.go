// Package identity resolves the parts of an account that Atmail needs: its
// PDS endpoint, its #atproto_kem key, and its public Atmail declaration.
//
// It wraps indigo atproto/identity for did:plc and root-hostname did:web, and
// applies the checks the TypeScript SDK applies. Lookups go through one
// hardened HTTP client (package safehttp). Results are cached for five
// minutes (spec §3.2). Failures are not cached: they are retryable.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	indigo "github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/validate"
)

// Defaults.
const (
	DefaultPLCURL   = "https://plc.directory"
	DefaultCacheTTL = 5 * time.Minute
	// DefaultCacheSize bounds each cache.
	DefaultCacheSize = 10_000
	// maxResponse bounds a JSON response (design §11).
	maxResponse = 8 << 20
)

// DeclarationCollection is the declaration's collection; its record key is
// "self".
const DeclarationCollection = "network.atmail.declaration"

// SupportedVersions are the Atmail versions this library implements.
var SupportedVersions = []int64{1}

// Errors. A failure that wraps none of these is retryable.
var (
	// ErrNoPDS: the DID document has no valid PDS service.
	ErrNoPDS = errors.New("identity: no https AtprotoPersonalDataServer service")
	// ErrNoKEMKey: the DID document has no P-256 #atproto_kem key.
	ErrNoKEMKey = errors.New("identity: no P-256 atproto_kem key")
	// ErrNoDeclaration: the account publishes no declaration.
	ErrNoDeclaration = errors.New("identity: no Atmail declaration")
	// ErrBadDeclaration: the declaration is malformed, does not match its
	// CID, or fails validation.
	ErrBadDeclaration = errors.New("identity: invalid Atmail declaration")
	// ErrUnsupportedVersion: the declaration advertises no supported version.
	ErrUnsupportedVersion = errors.New("identity: no supported Atmail version")
)

// Config sets up a Resolver.
type Config struct {
	// HTTP is the client for every lookup. Use a safehttp client.
	HTTP *http.Client
	// PLCURL is the PLC directory. Empty means DefaultPLCURL.
	PLCURL string
	// CacheTTL is the cache lifetime. Zero means DefaultCacheTTL.
	CacheTTL time.Duration
	// CacheSize bounds each cache. Zero means DefaultCacheSize.
	CacheSize int
	// UserAgent is sent on every request when set.
	UserAgent string
	// Now replaces time.Now, for tests.
	Now func() time.Time
}

// Resolver looks up identities and declarations.
type Resolver struct {
	cfg  Config
	dir  *indigo.BaseDirectory
	http *http.Client

	mu           sync.Mutex
	identities   *lru[syntax.DID, cached[*Identity]]
	declarations *lru[syntax.DID, cached[*Declaration]]
}

type cached[T any] struct {
	value T
	err   error // Only ErrNoDeclaration is cached.
	at    time.Time
}

// New returns a Resolver.
func New(cfg Config) (*Resolver, error) {
	if cfg.HTTP == nil {
		return nil, errors.New("identity: Config.HTTP is required")
	}
	if cfg.PLCURL == "" {
		cfg.PLCURL = DefaultPLCURL
	}
	if cfg.CacheTTL == 0 {
		cfg.CacheTTL = DefaultCacheTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.CacheSize <= 0 {
		cfg.CacheSize = DefaultCacheSize
	}
	return &Resolver{
		cfg:  cfg,
		http: cfg.HTTP,
		dir: &indigo.BaseDirectory{
			PLCURL:                 cfg.PLCURL,
			HTTPClient:             *cfg.HTTP,
			SkipHandleVerification: true,
			UserAgent:              cfg.UserAgent,
		},
		identities:   newLRU[syntax.DID, cached[*Identity]](cfg.CacheSize),
		declarations: newLRU[syntax.DID, cached[*Declaration]](cfg.CacheSize),
	}, nil
}

// Identity is a resolved DID.
type Identity struct {
	DID syntax.DID
	doc *indigo.Identity
}

// PDS returns the account's PDS endpoint: the atproto_pds service with type
// AtprotoPersonalDataServer and an https URL.
func (id *Identity) PDS() (string, error) {
	s, ok := id.doc.Services["atproto_pds"]
	if !ok || s.Type != "AtprotoPersonalDataServer" {
		return "", ErrNoPDS
	}
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", ErrNoPDS
	}
	return s.URL, nil
}

// AlsoKnownAs returns the document's alsoKnownAs URIs.
func (id *Identity) AlsoKnownAs() []string { return id.doc.AlsoKnownAs }

// KEMKey returns the account's #atproto_kem key as a P-256 did:key. indigo
// has already dropped keys whose controller is not the DID.
func (id *Identity) KEMKey() (string, error) {
	k, err := id.doc.GetPublicKey("atproto_kem")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoKEMKey, err)
	}
	if _, ok := k.(*atcrypto.PublicKeyP256); !ok {
		return "", ErrNoKEMKey
	}
	return k.DIDKey(), nil
}

// Lookup resolves did.
func (r *Resolver) Lookup(ctx context.Context, did syntax.DID) (*Identity, error) {
	if c, ok := fresh(r, r.identities, did); ok {
		return c.value, c.err
	}
	doc, err := r.dir.LookupDID(ctx, did)
	if err != nil {
		return nil, fmt.Errorf("identity: resolve %s: %w", did, err)
	}
	id := &Identity{DID: did, doc: doc}
	r.store(func() { r.identities.put(did, cached[*Identity]{value: id, at: r.cfg.Now()}) })
	return id, nil
}

// Declaration is an account's validated Atmail declaration.
type Declaration struct {
	DID syntax.DID
	// Mailbox is the mailbox space reference.
	Mailbox string
	// Version is the selected Atmail version.
	Version int64
	// Limits are the effective delivery limits.
	Limits validate.Limits
	// CID and Value are the record as fetched.
	CID   syntax.CID
	Value map[string]any
}

// Declaration fetches and validates did's declaration. It returns
// ErrNoDeclaration only when the PDS reports RecordNotFound; any other failure
// is retryable and is not cached.
func (r *Resolver) Declaration(ctx context.Context, did syntax.DID) (*Declaration, error) {
	if c, ok := fresh(r, r.declarations, did); ok {
		return c.value, c.err
	}
	d, err := r.fetchDeclaration(ctx, did)
	if err == nil || errors.Is(err, ErrNoDeclaration) {
		r.store(func() { r.declarations.put(did, cached[*Declaration]{value: d, err: err, at: r.cfg.Now()}) })
	}
	return d, err
}

// Invalidate drops cached results for did, so the next lookup refreshes them.
// Spec §3.2: refresh before initial publication and after host changes or
// failures.
func (r *Resolver) Invalidate(did syntax.DID) {
	r.store(func() {
		r.identities.remove(did)
		r.declarations.remove(did)
	})
}

func (r *Resolver) store(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn()
}

func fresh[T any](r *Resolver, m *lru[syntax.DID, cached[T]], did syntax.DID) (cached[T], bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := m.get(did)
	if !ok || r.cfg.Now().Sub(c.at) >= r.cfg.CacheTTL {
		return cached[T]{}, false
	}
	return c, true
}

func (r *Resolver) fetchDeclaration(ctx context.Context, did syntax.DID) (*Declaration, error) {
	id, err := r.Lookup(ctx, did)
	if err != nil {
		return nil, err
	}
	pds, err := id.PDS()
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(pds)
	if err != nil {
		return nil, ErrNoPDS
	}
	// The XRPC path replaces any path in the endpoint, as new URL() does in
	// the SDK.
	u.Path, u.RawPath = "/xrpc/com.atproto.repo.getRecord", ""
	u.RawQuery = url.Values{"repo": {did.String()}, "collection": {DeclarationCollection}, "rkey": {"self"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if r.cfg.UserAgent != "" {
		req.Header.Set("User-Agent", r.cfg.UserAgent)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("identity: fetch declaration: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("identity: read declaration: %w", err)
	}
	if len(body) > maxResponse {
		return nil, fmt.Errorf("identity: declaration response over %d bytes", maxResponse)
	}
	if resp.StatusCode != http.StatusOK {
		var xe struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &xe) == nil && xe.Error == "RecordNotFound" {
			return nil, ErrNoDeclaration
		}
		return nil, fmt.Errorf("identity: fetch declaration: HTTP %d %s", resp.StatusCode, xe.Error)
	}

	var rec struct {
		URI   string          `json:"uri"`
		CID   string          `json:"cid"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadDeclaration, err)
	}
	if want := "at://" + did.String() + "/" + DeclarationCollection + "/self"; rec.URI != want {
		return nil, fmt.Errorf("%w: uri %q", ErrBadDeclaration, rec.URI)
	}
	value, err := encoding.FromLexJSON(rec.Value)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadDeclaration, err)
	}
	cid, err := encoding.RecordCID(value)
	if err != nil || cid.String() != rec.CID {
		return nil, fmt.Errorf("%w: value does not match cid %q", ErrBadDeclaration, rec.CID)
	}
	if err := validate.Value(value, validate.Context{RecordKey: "self", OwnerDID: did.String()}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadDeclaration, err)
	}
	var versions []int64
	list, _ := value["versions"].([]any)
	for _, v := range list {
		if n, ok := v.(int64); ok {
			versions = append(versions, n)
		}
	}
	version := validate.SelectVersion(versions, SupportedVersions)
	if version == 0 {
		return nil, ErrUnsupportedVersion
	}
	limits, _ := value["limits"].(map[string]any)
	mailbox, _ := value["mailbox"].(string)
	return &Declaration{
		DID:     did,
		Mailbox: mailbox,
		Version: version,
		Limits:  validate.EffectiveLimits(limits),
		CID:     cid,
		Value:   value,
	}, nil
}
