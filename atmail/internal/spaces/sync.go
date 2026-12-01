package spaces

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/verify"
)

// Baseline is a verified repo state to sync from: the revision and the
// records at it.
type Baseline struct {
	Rev     syntax.TID
	Records []repo.Record
}

// Change is one op from listRepoOps. CID is empty for a delete.
type Change struct {
	Collection syntax.NSID
	RKey       syntax.RecordKey
	CID        syntax.CID
}

// Delta is a verified sync pass.
type Delta struct {
	// Commit is the repo's current commit, verified.
	Commit repo.Commit
	// Changes are the ops since the baseline, in order. Their values are not
	// returned: fetch records with GetRecord.
	Changes []Change
	// Baseline is the state after the changes, for the next pass.
	Baseline Baseline
}

// Sync reads every op since base.Rev with listRepoOps and verifies that they
// lead from base to the writer's current commit. Each page is a new request
// with a new MAC; its commit must verify. A pass that fails leaves base as it
// was. ErrRepoHistoryUnavailable means the caller needs a new snapshot.
func (c *Client) Sync(ctx context.Context, space syntax.SpaceRef, writer syntax.DID, base Baseline) (*Delta, error) {
	contents := repo.FromRecords(base.Records)
	var (
		changes []Change
		commit  repo.Commit
		cursor  string
		seen    = map[string]bool{}
	)
	for {
		if len(seen) >= MaxPages {
			return nil, fmt.Errorf("%w: %d pages", ErrPaginationLimit, MaxPages)
		}
		params := url.Values{"since": {base.Rev.String()}, "limit": {strconv.Itoa(c.cfg.PageSize)}}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		page, err := c.opsPage(ctx, space, writer, params)
		if err != nil {
			return nil, err
		}
		for _, op := range page.ops {
			contents.Apply(op)
			changes = append(changes, Change{Collection: op.Collection, RKey: op.RKey, CID: op.CID})
		}
		if len(changes) > MaxOps {
			return nil, fmt.Errorf("%w: over %d ops", ErrPaginationLimit, MaxOps)
		}
		commit = page.commit
		if page.cursor == "" {
			break
		}
		if seen[page.cursor] {
			return nil, fmt.Errorf("%w: cursor %q repeated", ErrPaginationLimit, page.cursor)
		}
		seen[page.cursor] = true
		cursor = page.cursor
	}
	if !contents.Matches(commit) {
		return nil, fmt.Errorf("%w: ops do not lead to commit %s", ErrRepoHistoryUnavailable, commit.Rev)
	}
	return &Delta{Commit: commit, Changes: changes, Baseline: Baseline{Rev: commit.Rev, Records: apply(base.Records, changes)}}, nil
}

type opsPage struct {
	ops    []repo.Op
	commit repo.Commit
	cursor string
}

func (c *Client) opsPage(ctx context.Context, space syntax.SpaceRef, writer syntax.DID, params url.Values) (*opsPage, error) {
	resp, err := c.do(ctx, space, "com.atproto.space.listRepoOps", writer, params, mac.CommitProfile)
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
		return nil, fmt.Errorf("%w: listRepoOps: %w", ErrMalformed, err)
	}
	commit, err := parseCommit(m["commit"])
	if err != nil {
		return nil, fmt.Errorf("%w: listRepoOps commit: %w", ErrMalformed, err)
	}
	if err := verify.Commit(commit, verify.CommitParams{Space: space, Repo: writer, MAC: resp.mac}); err != nil {
		return nil, err
	}
	page := &opsPage{commit: commit}
	if v, ok := m["cursor"]; ok {
		if page.cursor, ok = v.(string); !ok {
			return nil, fmt.Errorf("%w: listRepoOps cursor", ErrMalformed)
		}
	}
	raw, ok := m["ops"].([]any)
	if !ok {
		return nil, fmt.Errorf("%w: listRepoOps ops", ErrMalformed)
	}
	for _, r := range raw {
		op, err := parseOp(r)
		if err != nil {
			// The commit verified, so an op that cannot apply means the
			// history is unusable, as the SDK treats it.
			return nil, fmt.Errorf("%w: %w", ErrRepoHistoryUnavailable, err)
		}
		page.ops = append(page.ops, op)
	}
	return page, nil
}

func parseCommit(v any) (repo.Commit, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return repo.Commit{}, fmt.Errorf("not an object")
	}
	ver, ok := m["ver"].(int64)
	if !ok {
		return repo.Commit{}, fmt.Errorf("ver is not an integer")
	}
	str := func(k string) string { s, _ := m[k].(string); return s }
	did, err := syntax.ParseDID(str("repo"))
	if err != nil {
		return repo.Commit{}, err
	}
	space, err := syntax.ParseSpaceRef(str("space"))
	if err != nil {
		return repo.Commit{}, err
	}
	rev, err := syntax.ParseTID(str("rev"))
	if err != nil {
		return repo.Commit{}, err
	}
	data, ok := m["data"].(atdata.Bytes)
	if !ok {
		return repo.Commit{}, fmt.Errorf("data is not bytes")
	}
	return repo.Commit{Ver: ver, Repo: did, Space: space, Rev: rev, Data: []byte(data)}, nil
}

func parseOp(v any) (repo.Op, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return repo.Op{}, fmt.Errorf("op is not an object")
	}
	str := func(k string) string { s, _ := m[k].(string); return s }
	collection, err := syntax.ParseNSID(str("collection"))
	if err != nil {
		return repo.Op{}, err
	}
	rkey, err := syntax.ParseRecordKey(str("rkey"))
	if err != nil {
		return repo.Op{}, err
	}
	cidOf := func(k string) (syntax.CID, error) {
		switch x := m[k].(type) {
		case nil:
			return "", nil
		case string:
			return verify.ParseRecordCID(x)
		}
		return "", fmt.Errorf("op %s is not a string or null", k)
	}
	op := repo.Op{Collection: collection, RKey: rkey}
	if op.CID, err = cidOf("cid"); err != nil {
		return repo.Op{}, err
	}
	if op.Prev, err = cidOf("prev"); err != nil {
		return repo.Op{}, err
	}
	if op.CID == "" && op.Prev == "" {
		return repo.Op{}, fmt.Errorf("op has neither cid nor prev")
	}
	return op, nil
}

// apply returns records with changes applied, keyed by path, in first-seen
// order.
func apply(records []repo.Record, changes []Change) []repo.Record {
	type key struct {
		c syntax.NSID
		r syntax.RecordKey
	}
	index := map[key]int{}
	out := make([]repo.Record, 0, len(records))
	for _, r := range records {
		index[key{r.Collection, r.RKey}] = len(out)
		out = append(out, r)
	}
	for _, ch := range changes {
		k := key{ch.Collection, ch.RKey}
		i, ok := index[k]
		switch {
		case ch.CID == "" && ok:
			out[i].CID = "" // Removed below.
		case ch.CID != "" && ok:
			out[i].CID = ch.CID
		case ch.CID != "":
			index[k] = len(out)
			out = append(out, repo.Record{Collection: ch.Collection, RKey: ch.RKey, CID: ch.CID})
		}
	}
	kept := out[:0]
	for _, r := range out {
		if r.CID != "" {
			kept = append(kept, r)
		}
	}
	return kept
}
