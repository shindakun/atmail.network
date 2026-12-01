package atmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/identity"
	"github.com/shindakun/atmail.network/atmail/internal/safehttp"
	"github.com/shindakun/atmail.network/atmail/internal/spaces"
	"github.com/shindakun/atmail.network/atmail/validate"
)

// maxJSON bounds session responses, as the read client bounds others.
const maxJSON = 8 << 20

// spacesAdapter is the adapter over a session and the Spaces read client, as
// the SDK's SpacesAdapter is.
type spacesAdapter struct {
	session Session
	did     syntax.DID
	store   syntax.SpaceRef
	http    *http.Client
	ids     *identity.Resolver
	reader  *spaces.Client
	now     func() time.Time

	mu         sync.Mutex
	publishing map[string]bool
}

func newSpacesAdapter(cfg Config) (*spacesAdapter, error) {
	httpClient := safehttp.NewClient(safehttp.Config{AllowPrivate: cfg.Network.AllowPrivate, RootCAs: cfg.Network.RootCAs})
	ids, err := identity.New(identity.Config{HTTP: httpClient, PLCURL: cfg.Network.PLCURL, UserAgent: cfg.Network.UserAgent})
	if err != nil {
		return nil, err
	}
	a := &spacesAdapter{
		session: cfg.Session, did: cfg.Session.DID(), store: cfg.Store,
		http: httpClient, ids: ids, publishing: map[string]bool{}, now: cfg.Now,
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.reader, err = spaces.New(spaces.Config{HTTP: httpClient, Identity: ids, Granter: a, UserAgent: cfg.Network.UserAgent})
	if err != nil {
		return nil, err
	}
	return a, nil
}

// ---- Session XRPC ----

// own calls method on the account's PDS through the session. A nil body
// sends a GET with query; otherwise a POST with body as JSON or raw bytes.
func (a *spacesAdapter) own(ctx context.Context, method string, query url.Values, body any, contentType string, out any) error {
	u := "/xrpc/" + method
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var req *http.Request
	var err error
	switch b := body.(type) {
	case nil:
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	case []byte:
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", contentType)
		}
	default:
		var raw []byte
		if raw, err = json.Marshal(b); err == nil {
			req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
			if err == nil {
				req.Header.Set("Content-Type", "application/json")
			}
		}
	}
	if err != nil {
		return err
	}
	resp, err := a.session.Do(req)
	if err != nil {
		return fmt.Errorf("atmail: %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSON+1))
	if err != nil {
		return err
	}
	if len(data) > maxJSON {
		return fmt.Errorf("%w: %s response", spaces.ErrResponseLimit, method)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &spaces.RPCError{Status: resp.StatusCode}
		var xe struct{ Error, Message string }
		if json.Unmarshal(data, &xe) == nil {
			e.Code, e.Message = xe.Error, xe.Message
		}
		return e
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

func rpcCode(err error) string {
	var e *spaces.RPCError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// ---- Grants ----

// Grant issues a space credential: a delegation token from the own PDS, then
// authorizeSpaceSync on the space authority's PDS with a fresh key.
func (a *spacesAdapter) Grant(ctx context.Context, space syntax.SpaceRef) (spaces.Grant, error) {
	var del struct {
		Token string `json:"token"`
	}
	if err := a.own(ctx, "com.atproto.space.getDelegationToken", url.Values{"space": {space.String()}}, nil, "", &del); err != nil {
		return spaces.Grant{}, err
	}
	key, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		return spaces.Grant{}, err
	}
	pub, err := key.PublicKey()
	if err != nil {
		return spaces.Grant{}, err
	}
	id, err := a.ids.Lookup(ctx, space.SpaceAuthority())
	if err != nil {
		return spaces.Grant{}, err
	}
	pds, err := id.PDS()
	if err != nil {
		return spaces.Grant{}, err
	}
	u, err := url.Parse(pds)
	if err != nil {
		return spaces.Grant{}, err
	}
	u.Path, u.RawPath, u.RawQuery = "/xrpc/com.atproto.space.authorizeSpaceSync", "", ""
	body, _ := json.Marshal(map[string]string{"space": space.String(), "credentialKey": pub.DIDKey(), "delegationToken": del.Token})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return spaces.Grant{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.http.Do(req)
	if err != nil {
		return spaces.Grant{}, fmt.Errorf("atmail: authorizeSpaceSync: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSON))
	if err != nil {
		return spaces.Grant{}, err
	}
	if resp.StatusCode != http.StatusOK {
		e := &spaces.RPCError{Status: resp.StatusCode}
		var xe struct{ Error, Message string }
		if json.Unmarshal(data, &xe) == nil {
			e.Code, e.Message = xe.Error, xe.Message
		}
		return spaces.Grant{}, e
	}
	var out struct {
		Credential string `json:"credential"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Credential == "" {
		return spaces.Grant{}, fmt.Errorf("atmail: authorizeSpaceSync: malformed response")
	}
	return spaces.Grant{Credential: out.Credential, Key: key}, nil
}

// ---- Identity ----

func (a *spacesAdapter) resolveHandle(ctx context.Context, handle string) (syntax.DID, error) {
	var out struct {
		DID string `json:"did"`
	}
	if err := a.own(ctx, "com.atproto.identity.resolveHandle", url.Values{"handle": {handle}}, nil, "", &out); err != nil {
		return "", err
	}
	did, err := syntax.ParseDID(out.DID)
	if err != nil {
		return "", &Error{Code: CodeInvalidDid}
	}
	id, err := a.ids.Lookup(ctx, did)
	if err != nil {
		return "", err
	}
	if !slices.Contains(id.AlsoKnownAs(), "at://"+handle) {
		return "", &Error{Code: CodeHandleMismatch}
	}
	return did, nil
}

func (a *spacesAdapter) discover(ctx context.Context, did syntax.DID) (Recipient, error) {
	d, err := a.ids.Declaration(ctx, did)
	if errors.Is(err, identity.ErrNoDeclaration) {
		return Recipient{}, &Error{Code: CodeAtmailUnavailable, Err: err}
	}
	if errors.Is(err, identity.ErrUnsupportedVersion) {
		return Recipient{}, &Error{Code: CodeUnsupportedVersion, Err: err}
	}
	if err != nil {
		return Recipient{}, err
	}
	box, err := syntax.ParseSpaceRef(d.Mailbox)
	if err != nil {
		return Recipient{}, &Error{Code: CodeInvalidMailboxType, Err: err}
	}
	limits, _ := d.Value["limits"].(map[string]any)
	return Recipient{DID: did, Mailbox: box, Version: d.Version, Limits: limits}, nil
}

// ---- Reads ----

func (a *spacesAdapter) getDelivery(ctx context.Context, uri string) (*AuthenticatedDelivery, error) {
	mailbox, writer, rkey, err := parseDeliveryURI(uri)
	if err != nil {
		return nil, err
	}
	if r, _ := syntax.ParseSpaceRef(mailbox.String()); r.SpaceType().String() != typeMailbox {
		return nil, &Error{Code: CodeInvalidDeliveryURI}
	}
	rec, err := a.reader.GetRecord(ctx, mailbox, writer, collDelivery, syntax.RecordKey(rkey))
	if c := rpcCode(err); c == "RecordNotFound" || c == "RepoNotFound" {
		return nil, &Error{Code: CodeDeliveryNotFound, Err: err}
	}
	if err != nil {
		return nil, err
	}
	return &AuthenticatedDelivery{URI: rec.URI, CID: rec.CID, Value: rec.Value}, nil
}

func (a *spacesAdapter) listWriters(ctx context.Context, mailbox syntax.SpaceRef, cursor string) (*spaces.WritersPage, error) {
	return a.reader.ListWriters(ctx, mailbox, cursor, 0)
}

func (a *spacesAdapter) repoSnapshot(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID) (*spaces.Snapshot, error) {
	snap, err := a.reader.GetRepo(ctx, mailbox, writer)
	if rpcCode(err) == "RepoNotFound" {
		return nil, errRepoNotFound
	}
	return snap, err
}

func (a *spacesAdapter) repoDelta(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID, base spaces.Baseline) (*spaces.Delta, error) {
	return a.reader.Sync(ctx, mailbox, writer, base)
}

func (a *spacesAdapter) readBlob(ctx context.Context, blob atdata.Blob, space syntax.SpaceRef, writer syntax.DID, maxBytes int64) ([]byte, error) {
	return a.reader.GetBlob(ctx, space, writer, blob, maxBytes)
}

// storeRows reads the own store through a verified snapshot, as the SDK
// does, grouped by record key and collection. Only mail, state, and
// retention records are kept.
func (a *spacesAdapter) storeRows(ctx context.Context, store Store) (map[string]map[string]Snapshot, error) {
	snap, err := a.reader.GetRepo(ctx, store.Space, store.OwnerDID)
	if rpcCode(err) == "RepoNotFound" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows := map[string]map[string]Snapshot{}
	for _, r := range snap.Records {
		coll := r.Collection.String()
		if coll != collMail && coll != collState && coll != collRetention {
			continue
		}
		v, err := atdata.UnmarshalCBOR(r.Bytes)
		if err != nil {
			return nil, fmt.Errorf("atmail: own record %s/%s: %w", r.Collection, r.RKey, err)
		}
		key := r.RKey.String()
		if rows[key] == nil {
			rows[key] = map[string]Snapshot{}
		}
		rows[key][coll] = Snapshot{RecordKey: key, CID: r.CID, Value: v}
	}
	return rows, nil
}

func (a *spacesAdapter) getMail(ctx context.Context, store Store, recordKey string) (MailSnapshot, error) {
	rows, err := a.storeRows(ctx, store)
	if err != nil {
		return MailSnapshot{}, err
	}
	return mailFromRows(rows[recordKey])
}

func (a *spacesAdapter) storePairs(ctx context.Context, store Store) ([]PairSnapshot, error) {
	rows, err := a.storeRows(ctx, store)
	if err != nil {
		return nil, err
	}
	return pairsFromRows(rows)
}

// pairsFromRows keeps the present pairs of a store's rows.
func pairsFromRows(rows map[string]map[string]Snapshot) ([]PairSnapshot, error) {
	var out []PairSnapshot
	for _, r := range rows {
		snap, err := mailFromRows(r)
		if err != nil {
			return nil, err
		}
		if snap.Kind == MailPresent {
			out = append(out, *snap.Pair)
		}
	}
	return out, nil
}

// mailFromRows interprets the records under one mail key.
func mailFromRows(rows map[string]Snapshot) (MailSnapshot, error) {
	marker, hasMarker := rows[collRetention]
	if hasMarker {
		v := marker.Value
		if ver, _ := v["version"].(int64); ver != 1 || (v["status"] != "retained" && v["status"] != "deleted") {
			return MailSnapshot{}, &Error{Code: CodeInvalidRetentionMarker}
		}
		if v["status"] == "deleted" {
			return MailSnapshot{Kind: MailDeleted}, nil
		}
	}
	mail, hasMail := rows[collMail]
	state, hasState := rows[collState]
	if !hasMail && !hasState && !hasMarker {
		return MailSnapshot{Kind: MailAbsent}, nil
	}
	if !hasMail || !hasState {
		return MailSnapshot{}, &Error{Code: CodeInconsistentStore}
	}
	return MailSnapshot{Kind: MailPresent, Pair: &PairSnapshot{Mail: mail, State: state}}, nil
}

// ownRecord reads a record of the account's own repo in space through the
// session. It returns errNotFound when the record or repo is absent.
func (a *spacesAdapter) ownRecord(ctx context.Context, space syntax.SpaceRef, collection, rkey string) (*Snapshot, error) {
	var out struct {
		URI   string          `json:"uri"`
		CID   string          `json:"cid"`
		Value json.RawMessage `json:"value"`
	}
	err := a.own(ctx, "com.atproto.space.getRecord", url.Values{
		"space": {space.String()}, "repo": {a.did.String()}, "collection": {collection}, "rkey": {rkey},
	}, nil, "", &out)
	if c := rpcCode(err); c == "RecordNotFound" || c == "RepoNotFound" {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	v, err := fromJSON(out.Value)
	if err != nil {
		return nil, &Error{Code: CodeRecordMismatch, Err: err}
	}
	c, err := cidOf(v)
	if out.URI != fmt.Sprintf("%s/%s/%s/%s", space, a.did, collection, rkey) || err != nil || c.String() != out.CID {
		return nil, &Error{Code: CodeRecordMismatch}
	}
	return &Snapshot{RecordKey: rkey, CID: c, Value: v}, nil
}

// ---- Writes ----

// upload stores blobs on the own PDS and checks each returned reference.
func (a *spacesAdapter) upload(ctx context.Context, blobs []AttachmentData) error {
	for _, b := range blobs {
		if err := checkBlob(b.Blob, b.Bytes); err != nil {
			return err
		}
		var out struct {
			Blob json.RawMessage `json:"blob"`
		}
		if err := a.own(ctx, "com.atproto.repo.uploadBlob", nil, b.Bytes, b.Blob.MimeType, &out); err != nil {
			return err
		}
		wrapped, err := fromJSON([]byte(`{"b":` + string(out.Blob) + `}`))
		if err != nil {
			return &Error{Code: CodeBlobReferenceMismatch, Err: err}
		}
		got, ok := wrapped["b"].(atdata.Blob)
		if !ok || got.Ref.String() != b.Blob.Ref.String() || got.Size != b.Blob.Size || got.MimeType != b.Blob.MimeType {
			return &Error{Code: CodeBlobReferenceMismatch}
		}
	}
	return nil
}

type applyCreate struct {
	Type       string         `json:"$type"`
	Collection string         `json:"collection"`
	RKey       string         `json:"rkey"`
	Value      map[string]any `json:"value"`
}

func (a *spacesAdapter) applyWrites(ctx context.Context, space syntax.SpaceRef, writes []applyCreate) error {
	err := a.own(ctx, "com.atproto.space.applyWrites", nil, map[string]any{
		"space": space.String(), "repo": a.did.String(), "validate": false, "writes": writes,
	}, "", nil)
	if rpcCode(err) == "RecordAlreadyExists" {
		return &Error{Code: CodeWriteConflict, Err: err}
	}
	return err
}

func create(collection, rkey string, value map[string]any) applyCreate {
	return applyCreate{Type: "com.atproto.space.applyWrites#create", Collection: collection, RKey: rkey, Value: value}
}

// commit applies a create-only plan in one applyWrites batch, as the SDK's
// commit does. Plans that need CAS are refused before any upload.
func (a *spacesAdapter) commit(ctx context.Context, plan *storePlan, blobs []AttachmentData) error {
	if err := rule(plan.store.Space == a.store && plan.store.OwnerDID == a.did, CodeInvalidStore); err != nil {
		return err
	}
	for _, c := range plan.checks {
		if c.expected != "" {
			return ErrSpacesCasUnavailable
		}
	}
	paths := map[string]bool{}
	var writes []applyCreate
	for _, w := range plan.writes {
		if w.action != "create" {
			return ErrSpacesCasUnavailable
		}
		coll := str(w.value["$type"])
		path := coll + "/" + w.recordKey
		guarded := slices.ContainsFunc(plan.checks, func(c recordCheck) bool {
			return c.collection == coll && c.recordKey == w.recordKey && c.expected == ""
		})
		if paths[path] || !guarded {
			return &Error{Code: CodeInvalidStorePlan}
		}
		paths[path] = true
		if err := check(w.value, validate.Context{RecordKey: w.recordKey, OwnerDID: a.did.String()}); err != nil {
			return err
		}
		writes = append(writes, create(coll, w.recordKey, w.value))
	}
	if len(paths) != len(plan.checks) {
		return ErrSpacesCasUnavailable
	}
	if s := plan.suppression; s != nil {
		key, err := mailKey(s.sender, s.messageID)
		if err != nil {
			return err
		}
		if s.recipient != a.did || !paths[collMail+"/"+key] || !paths[collState+"/"+key] {
			return &Error{Code: CodeInvalidStorePlan}
		}
		writes = append(writes, create(collRetention, key, map[string]any{
			"$type": collRetention, "version": int64(1), "sender": s.sender.String(),
			"messageId": s.messageID, "recipient": s.recipient.String(), "status": "retained",
		}))
	} else {
		for _, w := range writes {
			if w.Collection != collDraft && w.Collection != "network.atmail.label" {
				return &Error{Code: CodeInvalidStorePlan}
			}
		}
	}
	for _, need := range plan.requiredBlobs {
		i := slices.IndexFunc(blobs, func(b AttachmentData) bool { return b.Blob.Ref.String() == need.Ref.String() })
		if i < 0 {
			return &Error{Code: CodeMissingBlob}
		}
		if err := checkBlob(need, blobs[i].Bytes); err != nil {
			return err
		}
	}
	if err := a.upload(ctx, blobs); err != nil {
		return err
	}
	if len(writes) == 0 {
		return nil
	}
	return a.applyWrites(ctx, a.store, writes)
}

// ---- Publication ----

// publishDelivery publishes one delivery and records it, as publishExact
// does. See docs/0004-m2-plan.md §4.1 for the reconciliation table.
func (a *spacesAdapter) publishDelivery(ctx context.Context, d PreparedDelivery, blobs []AttachmentData) (Publication, error) {
	a.mu.Lock()
	if a.publishing[d.URI] {
		a.mu.Unlock()
		return Publication{}, &Error{Code: CodePublicationInProgress}
	}
	a.publishing[d.URI] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.publishing, d.URI)
		a.mu.Unlock()
	}()
	return a.publishExact(ctx, d, blobs)
}

// bookkeepingKey is the record key of a delivery's attempt and confirmation:
// the CID of {uri}.
func bookkeepingKey(uri string) (string, error) {
	c, err := cidOf(map[string]any{"uri": uri})
	return c.String(), err
}

func (a *spacesAdapter) publishExact(ctx context.Context, d PreparedDelivery, blobs []AttachmentData) (Publication, error) {
	c, err := cidOf(d.Value)
	if err != nil {
		return Publication{}, err
	}
	sender := syntax.DID(str(obj(obj(d.Value["envelope"])["contents"])["sender"]))
	if sender != a.did || c != d.CID || d.URI != deliveryURI(d.Recipient.Mailbox, a.did, d.RecordKey) {
		return Publication{}, &Error{Code: CodePublicationMismatch}
	}
	key, err := bookkeepingKey(d.URI)
	if err != nil {
		return Publication{}, err
	}
	matches := func(s *Snapshot) bool { return str(s.Value["uri"]) == d.URI && str(s.Value["cid"]) == d.CID.String() }

	confirmed, err := a.ownRecord(ctx, a.store, collPublished, key)
	if err != nil && !errors.Is(err, errNotFound) {
		return Publication{}, err
	}
	if confirmed != nil {
		if !matches(confirmed) {
			return Publication{}, &Error{Code: CodePublicationMismatch}
		}
		return Publication{URI: d.URI, CID: d.CID, ConfirmedAt: str(confirmed.Value["confirmedAt"])}, nil
	}
	attempted, err := a.ownRecord(ctx, a.store, collAttempt, key)
	if err != nil && !errors.Is(err, errNotFound) {
		return Publication{}, err
	}
	if attempted != nil && !matches(attempted) {
		return Publication{}, &Error{Code: CodePublicationMismatch}
	}
	remote, err := a.ownRecord(ctx, d.Recipient.Mailbox, collDelivery, d.RecordKey)
	if err != nil && !errors.Is(err, errNotFound) {
		return Publication{}, err
	}
	if remote != nil && remote.CID != d.CID {
		return Publication{}, &Error{Code: CodePublicationMismatch}
	}
	if remote == nil {
		if attempted != nil {
			// Absence after an uncertain request may mean it was published
			// and cleaned up. Never publish again on that ambiguity.
			return Publication{}, &Error{Code: CodePublicationUncertain}
		}
		if err := a.upload(ctx, blobs); err != nil {
			return Publication{}, err
		}
		if err := a.applyWrites(ctx, a.store, []applyCreate{create(collAttempt, key, map[string]any{
			"$type": collAttempt, "version": int64(1), "uri": d.URI, "cid": d.CID.String(),
		})}); err != nil {
			return Publication{}, err
		}
		var out struct{ URI, CID string }
		if err := a.own(ctx, "com.atproto.space.createRecord", nil, map[string]any{
			"space": d.Recipient.Mailbox.String(), "repo": a.did.String(), "collection": collDelivery,
			"rkey": d.RecordKey, "record": d.Value, "validate": false,
		}, "", &out); err != nil {
			return Publication{}, err
		}
		if out.URI != d.URI || out.CID != d.CID.String() {
			return Publication{}, &Error{Code: CodePublicationMismatch}
		}
	}

	pub := Publication{URI: d.URI, CID: d.CID, ConfirmedAt: isoTime(a.now())}
	err = a.applyWrites(ctx, a.store, []applyCreate{create(collPublished, key, map[string]any{
		"$type": collPublished, "version": int64(1), "uri": pub.URI, "cid": pub.CID.String(), "confirmedAt": pub.ConfirmedAt,
	})})
	if CodeOf(err) == CodeWriteConflict {
		other, err := a.ownRecord(ctx, a.store, collPublished, key)
		if err != nil || !matches(other) {
			return Publication{}, &Error{Code: CodePublicationMismatch}
		}
		return Publication{URI: d.URI, CID: d.CID, ConfirmedAt: str(other.Value["confirmedAt"])}, nil
	}
	if err != nil {
		return Publication{}, err
	}
	return pub, nil
}
