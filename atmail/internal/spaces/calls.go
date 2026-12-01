package spaces

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/verify"
	"github.com/shindakun/atmail.network/atmail/validate"
)

// Writer is one entry of listWriters: the latest update to a repo in the
// space. It has no MAC, so Data is a claim to compare against a verified
// commit later.
type Writer struct {
	Repo     syntax.DID
	Removed  bool
	RepoRev  syntax.TID // Empty when Removed.
	Data     []byte     // Empty when Removed.
	SpaceRev syntax.TID
}

// WritersPage is one page of listWriters.
type WritersPage struct {
	Writers []Writer
	Cursor  string
}

// ListWriters returns one page of the space's writer set, from the space
// authority's PDS. limit zero leaves the server default.
func (c *Client) ListWriters(ctx context.Context, space syntax.SpaceRef, cursor string, limit int) (*WritersPage, error) {
	params := url.Values{}
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	if limit > 0 {
		params.Set("limit", strconv.Itoa(limit))
	}
	resp, err := c.do(ctx, space, "com.atproto.space.listWriters", "", params, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBounded(resp.Response, c.cfg.MaxJSON)
	if err != nil {
		return nil, err
	}
	m, err := encoding.FromLexJSON(body)
	if err != nil {
		return nil, fmt.Errorf("%w: listWriters: %w", ErrMalformed, err)
	}
	page := &WritersPage{}
	if v, ok := m["cursor"]; ok {
		if page.Cursor, ok = v.(string); !ok {
			return nil, fmt.Errorf("%w: listWriters cursor", ErrMalformed)
		}
	}
	repos, ok := m["repos"].([]any)
	if !ok {
		return nil, fmt.Errorf("%w: listWriters repos", ErrMalformed)
	}
	for i, r := range repos {
		w, err := parseWriter(r)
		if err != nil {
			return nil, fmt.Errorf("%w: listWriters repos[%d]: %w", ErrMalformed, i, err)
		}
		page.Writers = append(page.Writers, w)
	}
	return page, nil
}

func parseWriter(v any) (Writer, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return Writer{}, fmt.Errorf("not an object")
	}
	str := func(k string) string { s, _ := m[k].(string); return s }
	var w Writer
	var err error
	if w.Repo, err = syntax.ParseDID(str("repo")); err != nil {
		return Writer{}, err
	}
	if w.SpaceRev, err = syntax.ParseTID(str("spaceRev")); err != nil {
		return Writer{}, err
	}
	switch str("$type") {
	case "com.atproto.space.defs#repoRemoved":
		w.Removed = true
	case "com.atproto.space.defs#repoWrite":
		if w.RepoRev, err = syntax.ParseTID(str("repoRev")); err != nil {
			return Writer{}, err
		}
		data, ok := m["data"].(atdata.Bytes)
		if !ok {
			return Writer{}, fmt.Errorf("data is not bytes")
		}
		w.Data = []byte(data)
	default:
		return Writer{}, fmt.Errorf("unknown $type %q", str("$type"))
	}
	return w, nil
}

// Record is a verified record.
type Record struct {
	URI   string
	CID   syntax.CID
	Value map[string]any
	// JSON is the value as received.
	JSON json.RawMessage
}

// GetRecord fetches one record from the writer's PDS and verifies it: the
// requested URI, a record MAC naming its URI and CID, and a value that hashes
// to the CID.
func (c *Client) GetRecord(ctx context.Context, space syntax.SpaceRef, writer syntax.DID, collection syntax.NSID, rkey syntax.RecordKey) (*Record, error) {
	params := url.Values{"collection": {collection.String()}, "rkey": {rkey.String()}}
	resp, err := c.do(ctx, space, "com.atproto.space.getRecord", writer, params, mac.RecordProfile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBounded(resp.Response, c.cfg.MaxJSON)
	if err != nil {
		return nil, err
	}
	var wire struct {
		URI   string          `json:"uri"`
		CID   string          `json:"cid"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("%w: getRecord: %w", ErrMalformed, err)
	}
	uri := fmt.Sprintf("%s/%s/%s/%s", space, writer, collection, rkey)
	if wire.URI != uri {
		return nil, fmt.Errorf("%w: getRecord returned %q, not %q", verify.ErrRepo, wire.URI, uri)
	}
	value, err := encoding.FromLexJSON(wire.Value)
	if err != nil {
		return nil, fmt.Errorf("%w: getRecord value: %w", ErrMalformed, err)
	}
	if err := verify.Record(
		verify.RecordResponse{URI: wire.URI, CID: wire.CID, Value: value},
		verify.RecordParams{URI: uri, MAC: resp.mac},
	); err != nil {
		return nil, err
	}
	cid, _ := verify.ParseRecordCID(wire.CID)
	return &Record{URI: uri, CID: cid, Value: value, JSON: wire.Value}, nil
}

// Snapshot is a verified repo: its commit and all its records.
type Snapshot struct {
	Commit  repo.Commit
	Records []verify.RepoRecord
}

// Baseline returns the snapshot as a sync baseline.
func (s *Snapshot) Baseline() Baseline {
	b := Baseline{Rev: s.Commit.Rev, Records: make([]repo.Record, 0, len(s.Records))}
	for _, r := range s.Records {
		b.Records = append(b.Records, repo.Record{Collection: r.Collection, RKey: r.RKey, CID: r.CID})
	}
	return b
}

// GetRepo fetches the writer's whole repo as a STAR archive and verifies it:
// the commit against the MAC, every record, and the set against the commit.
func (c *Client) GetRepo(ctx context.Context, space syntax.SpaceRef, writer syntax.DID) (*Snapshot, error) {
	resp, err := c.do(ctx, space, "com.atproto.space.getRepo", writer, nil, mac.CommitProfile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBounded(resp.Response, c.cfg.MaxSTAR)
	if err != nil {
		return nil, err
	}
	commit, records, err := verify.RepoSTARAll(bytes.NewReader(body), verify.CommitParams{Space: space, Repo: writer, MAC: resp.mac})
	if err != nil {
		return nil, err
	}
	return &Snapshot{Commit: commit, Records: records}, nil
}

// GetBlob fetches a blob from the writer's PDS. It reads at most
// min(maxBytes, blob.Size) bytes and checks the bytes against the blob's CID,
// size, and type.
func (c *Client) GetBlob(ctx context.Context, space syntax.SpaceRef, writer syntax.DID, blob atdata.Blob, maxBytes int64) ([]byte, error) {
	limit := min(maxBytes, blob.Size)
	if limit < 0 {
		limit = 0
	}
	params := url.Values{"cid": {blob.Ref.String()}}
	resp, err := c.do(ctx, space, "com.atproto.space.getBlob", writer, params, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := readBounded(resp.Response, limit)
	if err != nil {
		return nil, err
	}
	if err := validate.Blob(blob, data); err != nil {
		return nil, err
	}
	return data, nil
}
