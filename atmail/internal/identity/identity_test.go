package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/safehttp"
	"github.com/shindakun/atmail.network/internal/testpki"
)

const (
	webDID = syntax.DID("did:web:bob.test")
	plcDID = syntax.DID("did:plc:ewvi7nxzyoun6zhxrhs64oiz")
)

// host is a fake network: DID documents, a PLC directory, and a PDS, all on
// one TLS server that answers for every *.test name.
type host struct {
	docs    map[string]map[string]any // by DID
	records map[string]string         // getRecord response body by repo DID
	status  map[string]int            // getRecord status by repo DID
	hits    atomic.Int32              // getRecord requests
	lastURL atomic.Value
}

func (h *host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("content-type", "application/json")
	switch {
	case r.URL.Path == "/.well-known/did.json":
		doc, ok := h.docs["did:web:"+r.Host]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
	case r.Host == "plc.test":
		doc, ok := h.docs[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
	case r.URL.Path == "/xrpc/com.atproto.repo.getRecord":
		h.hits.Add(1)
		h.lastURL.Store(r.URL.String())
		repo := r.URL.Query().Get("repo")
		if s := h.status[repo]; s != 0 {
			w.WriteHeader(s)
		}
		fmt.Fprint(w, h.records[repo])
	default:
		http.NotFound(w, r)
	}
}

func didDoc(did string, kem atcrypto.PublicKey, pds string) map[string]any {
	doc := map[string]any{
		"@context": []any{"https://www.w3.org/ns/did/v1"},
		"id":       did,
		"service": []any{map[string]any{
			"id": did + "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": pds,
		}},
	}
	if kem != nil {
		doc["verificationMethod"] = []any{map[string]any{
			"id": did + "#atproto_kem", "type": "Multikey", "controller": did, "publicKeyMultibase": kem.Multibase(),
		}}
	}
	return doc
}

func declaration(t *testing.T, did syntax.DID, mutate func(map[string]any)) string {
	t.Helper()
	value := map[string]any{
		"$type":    "network.atmail.declaration",
		"versions": []any{1},
		"mailbox":  "at:space/" + did.String() + "/network.atmail.mailbox/incoming",
		"limits":   map[string]any{"maxAttachments": 3},
	}
	if mutate != nil {
		mutate(value)
	}
	raw, _ := json.Marshal(value)
	lex, err := encoding.FromLexJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	cid, err := encoding.RecordCID(lex)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{
		"uri": "at://" + did.String() + "/network.atmail.declaration/self", "cid": cid.String(), "value": value,
	})
	return string(b)
}

type env struct {
	host *host
	kem  atcrypto.PublicKey
	r    *Resolver
	now  time.Time
}

func setup(t *testing.T, allowPrivate bool) *env {
	t.Helper()
	pki, err := testpki.New("bob.test", "carol.test", "pds.test", "plc.test")
	if err != nil {
		t.Fatal(err)
	}
	k, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		t.Fatal(err)
	}
	kem, _ := k.PublicKey()
	h := &host{
		docs: map[string]map[string]any{
			webDID.String(): didDoc(webDID.String(), kem, "https://pds.test"),
			plcDID.String(): didDoc(plcDID.String(), kem, "https://pds.test/base/path"),
		},
		records: map[string]string{},
		status:  map[string]int{},
	}
	h.records[webDID.String()] = declaration(t, webDID, nil)
	h.records[plcDID.String()] = declaration(t, plcDID, nil)
	srv := pki.Server(h)
	t.Cleanup(srv.Close)
	client := safehttp.NewClient(safehttp.Config{
		AllowPrivate: allowPrivate,
		RootCAs:      pki.Pool,
		Redirect:     func(string) string { return srv.Listener.Addr().String() },
	})
	e := &env{host: h, kem: kem, now: time.Unix(1795000000, 0)}
	r, err := New(Config{HTTP: client, PLCURL: "https://plc.test", Now: func() time.Time { return e.now }})
	if err != nil {
		t.Fatal(err)
	}
	e.r = r
	return e
}

func TestLookup(t *testing.T) {
	e := setup(t, true)
	for _, did := range []syntax.DID{webDID, plcDID} {
		id, err := e.r.Lookup(context.Background(), did)
		if err != nil {
			t.Fatalf("%s: %v", did, err)
		}
		pds, err := id.PDS()
		if err != nil || !strings.HasPrefix(pds, "https://pds.test") {
			t.Errorf("%s: PDS %q, %v", did, pds, err)
		}
		kem, err := id.KEMKey()
		if err != nil || kem != e.kem.DIDKey() {
			t.Errorf("%s: KEM %q, %v", did, kem, err)
		}
	}
}

func TestPDSAndKEMChecks(t *testing.T) {
	k256, _ := atcrypto.GeneratePrivateKeyK256()
	k256Pub, _ := k256.PublicKey()
	tests := []struct {
		name   string
		mutate func(doc map[string]any)
		pdsErr bool
		kemErr bool
	}{
		{"relative ids", func(d map[string]any) {
			d["service"].([]any)[0].(map[string]any)["id"] = "#atproto_pds"
			d["verificationMethod"].([]any)[0].(map[string]any)["id"] = "#atproto_kem"
		}, false, false},
		{"service type", func(d map[string]any) {
			d["service"].([]any)[0].(map[string]any)["type"] = "Other"
		}, true, false},
		{"http endpoint", func(d map[string]any) {
			d["service"].([]any)[0].(map[string]any)["serviceEndpoint"] = "http://pds.test"
		}, true, false},
		{"no service", func(d map[string]any) { delete(d, "service") }, true, false},
		{"no key", func(d map[string]any) { delete(d, "verificationMethod") }, false, true},
		{"key controller", func(d map[string]any) {
			d["verificationMethod"].([]any)[0].(map[string]any)["controller"] = "did:web:carol.test"
		}, false, true},
		{"secp256k1 key", func(d map[string]any) {
			d["verificationMethod"].([]any)[0].(map[string]any)["publicKeyMultibase"] = k256Pub.Multibase()
		}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t, true)
			tt.mutate(e.host.docs[webDID.String()])
			id, err := e.r.Lookup(context.Background(), webDID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := id.PDS(); (err != nil) != tt.pdsErr || (err != nil && !errors.Is(err, ErrNoPDS)) {
				t.Errorf("PDS: %v", err)
			}
			if _, err := id.KEMKey(); (err != nil) != tt.kemErr || (err != nil && !errors.Is(err, ErrNoKEMKey)) {
				t.Errorf("KEM: %v", err)
			}
		})
	}
}

func TestDeclaration(t *testing.T) {
	e := setup(t, true)
	ctx := context.Background()
	d, err := e.r.Declaration(ctx, webDID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != 1 || d.Mailbox != "at:space/did:web:bob.test/network.atmail.mailbox/incoming" ||
		d.Limits.MaxAttachments != 3 || d.Limits.MaxDeliveryBytes != 524288 || d.CID == "" {
		t.Fatalf("got %+v", d)
	}
	// The PDS endpoint's own path is replaced by the XRPC path.
	if _, err := e.r.Declaration(ctx, plcDID); err != nil {
		t.Fatal(err)
	}
	if u := e.host.lastURL.Load().(string); !strings.HasPrefix(u, "/xrpc/com.atproto.repo.getRecord?") ||
		!strings.Contains(u, "collection=network.atmail.declaration") || !strings.Contains(u, "rkey=self") {
		t.Fatalf("request %s", u)
	}

	// Cached for five minutes, then refreshed.
	hits := e.host.hits.Load()
	if _, err := e.r.Declaration(ctx, webDID); err != nil || e.host.hits.Load() != hits {
		t.Fatalf("not served from cache: %v", err)
	}
	e.now = e.now.Add(DefaultCacheTTL)
	if _, err := e.r.Declaration(ctx, webDID); err != nil || e.host.hits.Load() != hits+1 {
		t.Fatalf("not refreshed after the TTL: %v", err)
	}
	e.r.Invalidate(webDID)
	if _, err := e.r.Declaration(ctx, webDID); err != nil || e.host.hits.Load() != hits+2 {
		t.Fatalf("not refreshed after Invalidate: %v", err)
	}
}

func TestDeclarationAbsentAndRetryable(t *testing.T) {
	e := setup(t, true)
	ctx := context.Background()
	repo := webDID.String()

	e.host.status[repo] = http.StatusBadRequest
	e.host.records[repo] = `{"error":"RecordNotFound","message":"no record"}`
	if _, err := e.r.Declaration(ctx, webDID); !errors.Is(err, ErrNoDeclaration) {
		t.Fatalf("absent: %v", err)
	}
	hits := e.host.hits.Load()
	if _, err := e.r.Declaration(ctx, webDID); !errors.Is(err, ErrNoDeclaration) || e.host.hits.Load() != hits {
		t.Fatalf("absent result not cached: %v", err)
	}

	e.r.Invalidate(webDID)
	for _, resp := range []struct {
		status int
		body   string
	}{
		{http.StatusInternalServerError, `{"error":"InternalServerError"}`},
		{http.StatusBadRequest, `{"error":"InvalidRequest"}`},
		{http.StatusNotFound, `not json`},
	} {
		e.host.status[repo], e.host.records[repo] = resp.status, resp.body
		before := e.host.hits.Load()
		_, err := e.r.Declaration(ctx, webDID)
		if err == nil || errors.Is(err, ErrNoDeclaration) || errors.Is(err, ErrBadDeclaration) {
			t.Fatalf("%d %s: %v", resp.status, resp.body, err)
		}
		if _, err := e.r.Declaration(ctx, webDID); err == nil || e.host.hits.Load() != before+2 {
			t.Fatalf("%d: a failure was cached", resp.status)
		}
	}
}

func TestDeclarationRejects(t *testing.T) {
	e0 := setup(t, true)
	good := e0.host.records[webDID.String()]
	var rec map[string]any
	_ = json.Unmarshal([]byte(good), &rec)
	rewrite := func(f func(map[string]any)) string {
		c := map[string]any{}
		for k, v := range rec {
			c[k] = v
		}
		f(c)
		b, _ := json.Marshal(c)
		return string(b)
	}
	tests := map[string]struct {
		body string
		want error
	}{
		"other uri":         {rewrite(func(m map[string]any) { m["uri"] = "at://did:web:carol.test/network.atmail.declaration/self" }), ErrBadDeclaration},
		"other cid":         {rewrite(func(m map[string]any) { m["cid"] = "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244" }), ErrBadDeclaration},
		"not json":          {"{", ErrBadDeclaration},
		"mailbox elsewhere": {declaration(t, webDID, func(v map[string]any) { v["mailbox"] = "at:space/did:web:carol.test/network.atmail.mailbox/incoming" }), ErrBadDeclaration},
		"no versions":       {declaration(t, webDID, func(v map[string]any) { delete(v, "versions") }), ErrBadDeclaration},
		"version 2 only":    {declaration(t, webDID, func(v map[string]any) { v["versions"] = []any{2} }), ErrUnsupportedVersion},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			e := setup(t, true)
			e.host.records[webDID.String()] = tt.body
			if _, err := e.r.Declaration(context.Background(), webDID); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestPrivateAddressBlocked(t *testing.T) {
	e := setup(t, false)
	_, err := e.r.Lookup(context.Background(), webDID)
	if !errors.Is(err, safehttp.ErrPrivateAddress) {
		t.Fatalf("got %v", err)
	}
	// A failed lookup is not cached either.
	if _, err := e.r.Lookup(context.Background(), webDID); !errors.Is(err, safehttp.ErrPrivateAddress) {
		t.Fatalf("second lookup: %v", err)
	}
}

// A did:web document that redirects is not followed: safehttp returns the
// 302 itself, which indigo treats as a failed fetch.
func TestNoRedirects(t *testing.T) {
	var followed atomic.Bool
	pki, err := testpki.New("carol.test", "bob.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := pki.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "bob.test" {
			followed.Store(true)
		}
		http.Redirect(w, r, "https://bob.test/.well-known/did.json", http.StatusFound)
	}))
	defer srv.Close()
	client := safehttp.NewClient(safehttp.Config{AllowPrivate: true, RootCAs: pki.Pool, Redirect: func(string) string { return srv.Listener.Addr().String() }})
	r, err := New(Config{HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Lookup(context.Background(), "did:web:carol.test")
	if err == nil || followed.Load() || !strings.Contains(err.Error(), "302") {
		t.Fatalf("got %v, followed %v", err, followed.Load())
	}
}

func TestOversizedResponse(t *testing.T) {
	e := setup(t, true)
	e.host.records[webDID.String()] = `{"uri":"` + strings.Repeat("x", maxResponse) + `"}`
	_, err := e.r.Declaration(context.Background(), webDID)
	if err == nil || !strings.Contains(err.Error(), "over") {
		t.Fatalf("got %v", err)
	}
}

func TestNewRequiresClient(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New accepted no HTTP client")
	}
}

func TestLRU(t *testing.T) {
	c := newLRU[string, int](2)
	c.put("a", 1)
	c.put("b", 2)
	if v, ok := c.get("a"); !ok || v != 1 {
		t.Fatal("a missing")
	}
	c.put("c", 3) // Evicts b, the least recently used.
	if _, ok := c.get("b"); ok {
		t.Fatal("b not evicted")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("a evicted although recently used")
	}
	c.put("a", 10)
	if v, _ := c.get("a"); v != 10 || c.len() != 2 {
		t.Fatalf("update: %d, len %d", v, c.len())
	}
	c.remove("a")
	c.remove("missing")
	if c.len() != 1 {
		t.Fatalf("len %d", c.len())
	}
}

// A flood of lookups for distinct DIDs keeps the cache at its bound.
func TestCacheBounded(t *testing.T) {
	e := setup(t, true)
	e.r.cfg.CacheSize = 1
	e.r.identities, e.r.declarations = newLRU[syntax.DID, cached[*Identity]](1), newLRU[syntax.DID, cached[*Declaration]](1)
	for _, did := range []syntax.DID{webDID, plcDID, webDID} {
		if _, err := e.r.Lookup(context.Background(), did); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.r.identities.len(); n != 1 {
		t.Fatalf("cache holds %d", n)
	}
}
