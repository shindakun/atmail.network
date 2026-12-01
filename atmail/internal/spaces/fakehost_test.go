package spaces

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/identity"
	"github.com/shindakun/atmail.network/atmail/internal/safehttp"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/httpsig"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/kem"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/token"
	"github.com/shindakun/atmail.network/internal/conformance"
	"github.com/shindakun/atmail.network/internal/testpki"
)

const (
	writer    = syntax.DID("did:web:alice.test")
	authority = syntax.DID("did:web:bob.test")
	space     = syntax.SpaceRef("at:space/did:web:bob.test/network.atmail.mailbox/incoming")
	baseRev   = syntax.TID("3mbcq3p7ad42b")
	headRev   = syntax.TID("3mbcq3p7ad42c")
)

// storedRecord is a record the fake host holds.
type storedRecord struct {
	collection syntax.NSID
	rkey       syntax.RecordKey
	value      map[string]any
	bytes      []byte
	cid        syntax.CID
	json       json.RawMessage
}

// faults turn on misbehavior. The zero value is an honest host.
type faults struct {
	status        int    // Answer every request with this status and XRPC error.
	code          string // XRPC error name for status.
	retryAfter    string
	wrongSecret   bool // MAC under another secret.
	tamperValue   bool // getRecord value differs from its CID.
	wrongURI      bool // getRecord returns another record's URI.
	oversize      int  // Pad responses past this many bytes.
	noLength      bool // Stream bodies without Content-Length.
	redirect      bool // Answer with a redirect.
	repeatCursor  bool // listRepoOps loops on one cursor.
	endlessPages  bool // listRepoOps never ends.
	dropOp        bool // listRepoOps omits one op.
	tamperDigest  bool // getRepo commit data does not match the records.
	wrongBlob     bool // getBlob returns other bytes.
	badWriterData bool // listWriters entry without bytes.
}

type fakeHost struct {
	t       *testing.T
	kemPriv *ecdh.PrivateKey
	kemKey  atcrypto.PublicKey

	mu        sync.Mutex
	f         faults
	base      []storedRecord // The snapshot at baseRev.
	ops       []repo.Op      // Ops from baseRev to headRev.
	opRecords []storedRecord // Records the ops create, by CID.
	pageSize  int
	blob      []byte

	requests   atomic.Int32
	keyShares  sync.Map // Every key share seen.
	audiences  sync.Map // method -> audience
	lastMethod atomic.Value
}

func (h *fakeHost) set(f faults) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.f = f
}

func (h *fakeHost) faults() faults {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.f
}

func record(t *testing.T, collection, rkey string, value map[string]any) storedRecord {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	lex, err := encoding.FromLexJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encoding.Encode(lex)
	if err != nil {
		t.Fatal(err)
	}
	cid, err := encoding.RecordCID(lex)
	if err != nil {
		t.Fatal(err)
	}
	return storedRecord{collection: syntax.NSID(collection), rkey: syntax.RecordKey(rkey), value: lex, bytes: b, cid: cid, json: raw}
}

func (h *fakeHost) headRecords() []repo.Record {
	var out []repo.Record
	for _, r := range h.base {
		out = append(out, repo.Record{Collection: r.collection, RKey: r.rkey, CID: r.cid})
	}
	return apply(out, changesOf(h.ops))
}

func changesOf(ops []repo.Op) []Change {
	var out []Change
	for _, op := range ops {
		out = append(out, Change{Collection: op.Collection, RKey: op.RKey, CID: op.CID})
	}
	return out
}

func (h *fakeHost) commit(rev syntax.TID, records []repo.Record) repo.Commit {
	return repo.FromRecords(records).Commit(space, writer, rev)
}

func (h *fakeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f := h.faults()
	switch {
	case r.URL.Path == "/.well-known/did.json":
		h.serveDID(w, r)
		return
	case f.redirect:
		http.Redirect(w, r, "https://pds.test/elsewhere", http.StatusFound)
		return
	case f.status != 0:
		if f.retryAfter != "" {
			w.Header().Set("Retry-After", f.retryAfter)
		}
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(f.status)
		fmt.Fprintf(w, `{"error":%q,"message":"fault"}`, f.code)
		return
	}
	h.requests.Add(1)
	method := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	h.lastMethod.Store(method)
	q := r.URL.Query()

	// The credential signature, as the PDS checks it.
	cred, err := token.ParseCredential(strings.TrimPrefix(r.Header.Get("authorization"), httpsig.Scheme+" "))
	if err != nil {
		http.Error(w, `{"error":"BadJwt"}`, http.StatusUnauthorized)
		return
	}
	if err := httpsig.Verify(r.Header, cred.KeyID); err != nil {
		http.Error(w, `{"error":"BadSpaceSignature"}`, http.StatusUnauthorized)
		return
	}
	audience := r.Header.Get(httpsig.AudienceHeader)
	h.audiences.Store(method, audience)
	want := q.Get("repo")
	if method == "com.atproto.space.listWriters" {
		want = authority.String()
	}
	if audience != want || q.Get("space") != space.String() {
		http.Error(w, `{"error":"BadSpaceAudience"}`, http.StatusUnauthorized)
		return
	}

	switch method {
	case "com.atproto.space.listWriters":
		h.serveWriters(w, f)
	case "com.atproto.space.getRecord":
		h.serveRecord(w, r, f)
	case "com.atproto.space.getRepo":
		h.serveRepo(w, r, f)
	case "com.atproto.space.listRepoOps":
		h.serveOps(w, r, f)
	case "com.atproto.space.getBlob":
		data := h.blob
		if f.wrongBlob {
			data = []byte(strings.Repeat("x", len(data)))
		}
		h.write(w, f, "application/octet-stream", data)
	default:
		http.NotFound(w, r)
	}
}

func (h *fakeHost) serveDID(w http.ResponseWriter, r *http.Request) {
	did := "did:web:" + r.Host
	doc := map[string]any{
		"id": did,
		"service": []any{map[string]any{
			"id": did + "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": "https://pds.test",
		}},
	}
	if did == writer.String() {
		doc["verificationMethod"] = []any{map[string]any{
			"id": did + "#atproto_kem", "type": "Multikey", "controller": did, "publicKeyMultibase": h.kemKey.Multibase(),
		}}
	}
	w.Header().Set("content-type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

// write sends body, padded past f.oversize, with or without Content-Length.
func (h *fakeHost) write(w http.ResponseWriter, f faults, contentType string, body []byte) {
	if f.oversize > 0 && len(body) <= f.oversize {
		if contentType == "application/json" {
			body = append(body[:len(body)-1], []byte(`,"pad":"`+strings.Repeat("x", f.oversize)+`"}`)...)
		} else {
			body = append(body, make([]byte, f.oversize)...)
		}
	}
	w.Header().Set("content-type", contentType)
	if f.noLength {
		// Flushing before the body makes net/http send it chunked.
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
	}
	_, _ = w.Write(body)
}

// sign answers the request's MAC request for covered.
func (h *fakeHost) sign(w http.ResponseWriter, r *http.Request, p mac.Profile, covered string, f faults) bool {
	req, ok, err := mac.ParseRequest(r.Header.Get("accept-signature"), p)
	if err != nil || !ok {
		http.Error(w, `{"error":"InvalidSpaceMac"}`, http.StatusBadRequest)
		return false
	}
	h.keyShares.Store(req.KeyShare, true)
	secret, err := kem.Decapsulate(h.kemPriv, req.KeyShare)
	if err != nil {
		http.Error(w, `{"error":"InvalidSpaceMac"}`, http.StatusBadRequest)
		return false
	}
	if f.wrongSecret {
		secret[0] ^= 1
	}
	signed, err := mac.Sign(p, covered, req, secret)
	if err != nil {
		h.t.Error(err)
		return false
	}
	for k, v := range signed {
		w.Header()[k] = v
	}
	return true
}

func (h *fakeHost) serveWriters(w http.ResponseWriter, f faults) {
	c := h.commit(headRev, h.headRecords())
	data := map[string]any{"$bytes": base64.RawStdEncoding.EncodeToString(c.Data)}
	if f.badWriterData {
		data = map[string]any{"$link": "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"}
	}
	body, _ := json.Marshal(map[string]any{
		"repos": []any{
			map[string]any{"$type": "com.atproto.space.defs#repoWrite", "repo": writer, "repoRev": headRev, "data": data, "spaceRev": "3mbcq3p7ad42d"},
			map[string]any{"$type": "com.atproto.space.defs#repoRemoved", "repo": "did:web:carol.test", "spaceRev": "3mbcq3p7ad42e"},
		},
		"cursor": "next",
	})
	h.write(w, f, "application/json", body)
}

func (h *fakeHost) find(collection, rkey string) *storedRecord {
	for _, r := range append(append([]storedRecord{}, h.base...), h.opRecords...) {
		if r.collection.String() == collection && r.rkey.String() == rkey {
			r := r
			return &r
		}
	}
	return nil
}

func (h *fakeHost) serveRecord(w http.ResponseWriter, r *http.Request, f faults) {
	q := r.URL.Query()
	rec := h.find(q.Get("collection"), q.Get("rkey"))
	if rec == nil {
		http.Error(w, `{"error":"RecordNotFound"}`, http.StatusBadRequest)
		return
	}
	uri := fmt.Sprintf("%s/%s/%s/%s", space, writer, rec.collection, rec.rkey)
	covered, _ := mac.RecordHeader(uri, rec.cid)
	if !h.sign(w, r, mac.RecordProfile, covered, f) {
		return
	}
	value := rec.json
	if f.tamperValue {
		value = json.RawMessage(strings.Replace(string(value), `"hello"`, `"hullo"`, 1))
	}
	if f.wrongURI {
		uri += "x"
	}
	body, _ := json.Marshal(map[string]any{"uri": uri, "cid": rec.cid, "value": value})
	h.write(w, f, "application/json", body)
}

func (h *fakeHost) serveRepo(w http.ResponseWriter, r *http.Request, f faults) {
	var records []repo.Record
	for _, rec := range h.base {
		records = append(records, repo.Record{Collection: rec.collection, RKey: rec.rkey, CID: rec.cid})
	}
	c := h.commit(baseRev, records)
	if f.tamperDigest {
		c.Data = append([]byte{}, c.Data...)
		c.Data[0] ^= 1
	}
	covered, _ := mac.CommitHeader(c)
	if !h.sign(w, r, mac.CommitProfile, covered, f) {
		return
	}
	h.write(w, f, "application/vnd.dasl.star", h.star(c))
}

// star writes a repo archive: canonical metadata and records in path order.
func (h *fakeHost) star(c repo.Commit) []byte {
	varint := func(n int) []byte {
		var out []byte
		for n >= 0x80 {
			out = append(out, byte(n)|0x80)
			n >>= 7
		}
		return append(out, byte(n))
	}
	meta, err := atdata.MarshalCBOR(map[string]any{
		"$type": "atproto-space-repo", "ver": c.Ver, "repo": c.Repo.String(),
		"space": c.Space.String(), "rev": c.Rev.String(), "data": atdata.Bytes(c.Data),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	out := append(append([]byte{0x2a, 0x6c, 0x01, 0x00}, varint(len(meta))...), meta...)
	recs := append([]storedRecord{}, h.base...)
	sort.Slice(recs, func(i, j int) bool {
		return string(recs[i].collection)+"/"+string(recs[i].rkey) < string(recs[j].collection)+"/"+string(recs[j].rkey)
	})
	for _, r := range recs {
		key := []byte(string(r.collection) + "/" + string(r.rkey))
		out = append(out, 0x01)
		out = append(append(out, varint(len(key))...), key...)
		out = append(append(out, varint(len(r.bytes))...), r.bytes...)
	}
	return append(out, 0x00)
}

func (h *fakeHost) serveOps(w http.ResponseWriter, r *http.Request, f faults) {
	q := r.URL.Query()
	if q.Get("since") != baseRev.String() {
		http.Error(w, `{"error":"InvalidCursor"}`, http.StatusBadRequest)
		return
	}
	ops := h.ops
	if f.dropOp {
		ops = ops[1:]
	}
	start := 0
	if c := q.Get("cursor"); c != "" {
		fmt.Sscanf(c, "p%d", &start)
	}
	end := min(start+h.pageSize, len(ops))
	cursor := ""
	if end < len(ops) {
		cursor = fmt.Sprintf("p%d", end)
	}
	if f.repeatCursor {
		cursor = "p0"
		start, end = 0, min(1, len(ops))
	}
	if f.endlessPages {
		cursor = fmt.Sprintf("p%d", start+1)
		start, end = 0, 0
	}
	c := h.commit(headRev, h.headRecords())
	covered, _ := mac.CommitHeader(c)
	if !h.sign(w, r, mac.CommitProfile, covered, f) {
		return
	}
	var page []any
	for _, op := range ops[start:end] {
		entry := map[string]any{"rev": headRev, "collection": op.Collection, "rkey": op.RKey, "cid": nil, "prev": nil}
		if op.CID != "" {
			entry["cid"] = op.CID
		}
		if op.Prev != "" {
			entry["prev"] = op.Prev
		}
		page = append(page, entry)
	}
	resp := map[string]any{
		"ops": page,
		"commit": map[string]any{
			"ver": c.Ver, "repo": c.Repo, "space": c.Space, "rev": c.Rev,
			"data": map[string]any{"$bytes": base64.RawStdEncoding.EncodeToString(c.Data)},
		},
	}
	if page == nil {
		resp["ops"] = []any{}
	}
	if cursor != "" {
		resp["cursor"] = cursor
	}
	body, _ := json.Marshal(resp)
	h.write(w, f, "application/json", body)
}

// granter issues credentials bound to fresh keys and counts its calls.
type granter struct {
	now   func() time.Time
	calls atomic.Int32
	// lifetime of each credential.
	lifetime time.Duration
	// wrongKey binds the credential to another key.
	wrongKey bool
}

func (g *granter) Grant(_ context.Context, s syntax.SpaceRef) (Grant, error) {
	g.calls.Add(1)
	key, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		return Grant{}, err
	}
	bound := key
	if g.wrongKey {
		bound, _ = atcrypto.GeneratePrivateKeyP256()
	}
	pub, _ := bound.PublicKey()
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	iat := g.now().Unix()
	jwt := enc(map[string]any{"alg": "ES256", "typ": token.CredentialTyp, "kid": token.Kid}) + "." +
		enc(map[string]any{
			"iss": authority, "sub": s, "cnf": map[string]any{"kid": pub.DIDKey()},
			"iat": iat, "exp": iat + int64(g.lifetime/time.Second), "jti": fmt.Sprintf("j%d", g.calls.Load()),
		}) + ".c2ln"
	return Grant{Credential: jwt, Key: key}, nil
}

type harness struct {
	host    *fakeHost
	client  *Client
	granter *granter
	now     time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	pki, err := testpki.New("alice.test", "bob.test", "pds.test")
	if err != nil {
		t.Fatal(err)
	}
	kemKey, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		t.Fatal(err)
	}
	kemPriv, err := ecdh.P256().NewPrivateKey(kemKey.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	kemPub, _ := kemKey.PublicKey()

	delivery, err := conformance.Read("records/delivery.json")
	if err != nil {
		t.Fatal(err)
	}
	var deliveryValue map[string]any
	_ = json.Unmarshal(delivery, &deliveryValue)
	blob, err := os.ReadFile(filepath.Join(conformance.Dir(), "blobs", "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}

	h := &fakeHost{t: t, kemPriv: kemPriv, kemKey: kemPub, pageSize: 2, blob: blob}
	h.base = []storedRecord{
		record(t, "network.atmail.delivery", "3mbcq3p7ad401", deliveryValue),
		record(t, "network.atmail.test", "3mbcq3p7ad402", map[string]any{"$type": "network.atmail.test", "text": "hello"}),
		record(t, "network.atmail.test", "3mbcq3p7ad403", map[string]any{"$type": "network.atmail.test", "text": "world"}),
	}
	added := record(t, "network.atmail.test", "3mbcq3p7ad404", map[string]any{"$type": "network.atmail.test", "text": "new"})
	updated := record(t, "network.atmail.test", "3mbcq3p7ad402", map[string]any{"$type": "network.atmail.test", "text": "edited"})
	h.opRecords = []storedRecord{added}
	h.ops = []repo.Op{
		{Collection: added.collection, RKey: added.rkey, CID: added.cid},
		{Collection: updated.collection, RKey: updated.rkey, CID: updated.cid, Prev: h.base[1].cid},
		{Collection: h.base[2].collection, RKey: h.base[2].rkey, Prev: h.base[2].cid},
	}
	srv := pki.Server(h)
	t.Cleanup(srv.Close)

	hn := &harness{host: h, now: time.Unix(1795000000, 0)}
	now := func() time.Time { return hn.now }
	httpClient := safehttp.NewClient(safehttp.Config{
		AllowPrivate: true,
		RootCAs:      pki.Pool,
		Redirect:     func(string) string { return srv.Listener.Addr().String() },
	})
	ids, err := identity.New(identity.Config{HTTP: httpClient, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	hn.granter = &granter{now: now, lifetime: 600 * time.Second}
	hn.client, err = New(Config{HTTP: httpClient, Identity: ids, Granter: hn.granter, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return hn
}
