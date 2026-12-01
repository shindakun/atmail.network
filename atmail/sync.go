package atmail

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/spaces"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
)

// writerHistory is how long a writer-set cursor stays trusted. After it, a
// pass re-enumerates every writer (design §8.2).
const writerHistory = 72 * time.Hour

// Sync codes.
const (
	CodeSyncInProgress           Code = "SyncInProgress"
	CodeInvalidMailboxCheckpoint Code = "InvalidMailboxCheckpoint"
	CodeInvalidWriterOrder       Code = "InvalidWriterOrder"
	CodeInvalidSyncCursor        Code = "InvalidSyncCursor"
	CodeRepoBehindAnnouncement   Code = "RepoBehindAnnouncement"
	CodeRepoHistoryUnavailable   Code = "RepoHistoryUnavailable"
)

// MailboxProgress is the sync position in a mailbox. It is a local
// optimization: retained mail and retention markers stay authoritative.
type MailboxProgress struct {
	Version int             `json:"version"`
	Mailbox syntax.SpaceRef `json:"mailbox"`
	Store   syntax.SpaceRef `json:"store"`
	// SpaceCursor is the last writer-set update a pass completed. It is
	// empty until a pass completes.
	SpaceCursor  syntax.TID `json:"spaceCursor,omitempty"`
	LastSyncedAt time.Time  `json:"lastSyncedAt"`
	// Writers maps each synced writer to the repo revision it reached.
	Writers map[syntax.DID]syntax.TID `json:"writers"`
}

// MailboxProgressStore persists progress. SaveProgress must be durable when
// it returns.
type MailboxProgressStore interface {
	LoadProgress(ctx context.Context, mailbox syntax.SpaceRef) (*MailboxProgress, error)
	SaveProgress(ctx context.Context, p *MailboxProgress) error
}

// Mirror is the verified record set of one writer's repo at a revision.
type Mirror struct {
	Rev     syntax.TID     `json:"rev"`
	Records []MirrorRecord `json:"records"`
}

// MirrorRecord is one record of a mirror.
type MirrorRecord struct {
	Collection syntax.NSID      `json:"collection"`
	RKey       syntax.RecordKey `json:"rkey"`
	CID        syntax.CID       `json:"cid"`
}

func mirrorOf(b spaces.Baseline) *Mirror {
	m := &Mirror{Rev: b.Rev, Records: make([]MirrorRecord, len(b.Records))}
	for i, r := range b.Records {
		m.Records[i] = MirrorRecord(r)
	}
	return m
}

func (m *Mirror) baseline() spaces.Baseline {
	b := spaces.Baseline{Rev: m.Rev, Records: make([]repo.Record, len(m.Records))}
	for i, r := range m.Records {
		b.Records[i] = repo.Record(r)
	}
	return b
}

// MirrorStore persists the verified records of each writer's repo, so a
// restart can sync by ops instead of a full snapshot (gap G8).
type MirrorStore interface {
	LoadMirror(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID) (*Mirror, error)
	SaveMirror(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID, m *Mirror) error
}

// Admission decides which writers sync, before any request to their repos
// (docs/0007 §7). The zero value admits every writer without limit.
type Admission struct {
	// Blocked writers are skipped.
	Blocked func(ctx context.Context, writer syntax.DID) (bool, error)
	// Known reports writers whose mail imports. Others are screened: reported
	// through SyncOptions.OnScreened and not fetched. Nil admits all.
	Known func(ctx context.Context, writer syntax.DID) (bool, error)
	// WriterBudget is the most writers one pass syncs. A pass that reaches
	// it stops early; the next pass continues. Zero means no limit.
	WriterBudget int
}

// SyncOptions control one pass.
type SyncOptions struct {
	// Full re-enumerates every writer and fetches full snapshots. Use it after
	// accepting a screened sender.
	Full bool
	// Read and Labels set the state of imported mail.
	Read   bool
	Labels []string
	// OnRejected receives each delivery that fails validation. The pass
	// continues.
	OnRejected func(uri string, err error)
	// OnScreened receives each writer that Admission screened.
	OnScreened func(writer syntax.DID)
}

// SyncResult counts one pass.
type SyncResult struct {
	Received, Duplicates, AlreadyDeleted, Rejected, Unavailable int
	Screened, Blocked                                           int
	// Incomplete is true when the writer budget stopped the pass.
	Incomplete bool
}

// memoryProgress keeps progress and mirrors in memory.
type memoryProgress struct {
	mu       sync.Mutex
	progress map[syntax.SpaceRef]*MailboxProgress
	mirrors  map[string]*Mirror
}

func newMemoryProgress() *memoryProgress {
	return &memoryProgress{progress: map[syntax.SpaceRef]*MailboxProgress{}, mirrors: map[string]*Mirror{}}
}

func (m *memoryProgress) LoadProgress(_ context.Context, mailbox syntax.SpaceRef) (*MailboxProgress, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return copyProgress(m.progress[mailbox]), nil
}

func (m *memoryProgress) SaveProgress(_ context.Context, p *MailboxProgress) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progress[p.Mailbox] = copyProgress(p)
	return nil
}

func (m *memoryProgress) LoadMirror(_ context.Context, mailbox syntax.SpaceRef, writer syntax.DID) (*Mirror, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mirrors[mailbox.String()+"/"+writer.String()], nil
}

func (m *memoryProgress) SaveMirror(_ context.Context, mailbox syntax.SpaceRef, writer syntax.DID, b *Mirror) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mirrors[mailbox.String()+"/"+writer.String()] = b
	return nil
}

func copyProgress(p *MailboxProgress) *MailboxProgress {
	if p == nil {
		return nil
	}
	c := *p
	c.Writers = make(map[syntax.DID]syntax.TID, len(p.Writers))
	for k, v := range p.Writers {
		c.Writers[k] = v
	}
	return &c
}

// errRepoNotFound is an absent writer repo: an empty source.
var errRepoNotFound = errors.New("repo not found")

// SyncMailbox imports new deliveries from the mailbox, as mailbox-sync.ts
// does, with admission before any repo request. Progress is saved after each
// writer, so an interrupted pass resumes. A delivery that fails validation is
// counted and skipped (gap G7); a network or integrity failure stops the pass.
func (c *Client) SyncMailbox(ctx context.Context, opts SyncOptions) (*SyncResult, error) {
	if !c.syncing.TryLock() {
		return nil, &Error{Code: CodeSyncInProgress}
	}
	defer c.syncing.Unlock()

	p, err := c.cfg.Progress.LoadProgress(ctx, c.cfg.Mailbox)
	if err != nil {
		return nil, err
	}
	if p == nil {
		p = &MailboxProgress{Version: 1, Mailbox: c.cfg.Mailbox, Store: c.store.Space, Writers: map[syntax.DID]syntax.TID{}}
	}
	if p.Version != 1 || p.Mailbox != c.cfg.Mailbox || p.Store != c.store.Space || p.Writers == nil {
		return nil, &Error{Code: CodeInvalidMailboxCheckpoint}
	}
	started := c.cfg.Now()
	enumerateAll := opts.Full || p.SpaceCursor == "" || p.LastSyncedAt.IsZero() ||
		started.Sub(p.LastSyncedAt) >= writerHistory || p.LastSyncedAt.After(started)
	var cursor, last syntax.TID
	if !enumerateAll {
		cursor, last = p.SpaceCursor, p.SpaceCursor
	}
	result := &SyncResult{}
	seenCursors := map[syntax.TID]bool{}
	seenWriters := map[syntax.DID]bool{}
	synced := 0

	for {
		if cursor != "" {
			if seenCursors[cursor] {
				return nil, &Error{Code: CodeInvalidSyncCursor}
			}
			seenCursors[cursor] = true
		}
		page, err := c.ad.listWriters(ctx, c.cfg.Mailbox, cursor.String())
		if err != nil {
			return nil, err
		}
		for _, w := range page.Writers {
			if last != "" && w.SpaceRev <= last {
				return nil, &Error{Code: CodeInvalidWriterOrder}
			}
			seenWriters[w.Repo] = true
			if w.Removed {
				delete(p.Writers, w.Repo)
			} else if opts.Full || p.Writers[w.Repo] != w.RepoRev {
				admitted, err := c.admit(ctx, w.Repo, opts, result)
				if err != nil {
					return nil, err
				}
				if admitted {
					if b := c.cfg.Admission.WriterBudget; b > 0 && synced >= b {
						result.Incomplete = true
						return result, nil
					}
					since := p.Writers[w.Repo]
					if opts.Full {
						since = ""
					}
					rev, err := c.syncRepo(ctx, w, since, opts, result)
					if err != nil {
						return nil, err
					}
					p.Writers[w.Repo] = rev
					synced++
				}
			}
			last = w.SpaceRev
			// Only per-writer progress moves here. The space cursor stays at
			// the last complete pass until every writer is processed.
			if err := c.cfg.Progress.SaveProgress(ctx, p); err != nil {
				return nil, err
			}
		}
		if page.Cursor == "" {
			break
		}
		if len(page.Writers) == 0 || syntax.TID(page.Cursor) != last {
			return nil, &Error{Code: CodeInvalidSyncCursor}
		}
		cursor = syntax.TID(page.Cursor)
	}

	if enumerateAll {
		for repo := range p.Writers {
			if !seenWriters[repo] {
				delete(p.Writers, repo)
			}
		}
	}
	p.SpaceCursor, p.LastSyncedAt = last, started
	if err := c.cfg.Progress.SaveProgress(ctx, p); err != nil {
		return nil, err
	}
	return result, nil
}

// admit applies the admission policy to one writer.
func (c *Client) admit(ctx context.Context, writer syntax.DID, opts SyncOptions, result *SyncResult) (bool, error) {
	a := c.cfg.Admission
	if a.Blocked != nil {
		blocked, err := a.Blocked(ctx, writer)
		if err != nil {
			return false, err
		}
		if blocked {
			result.Blocked++
			return false, nil
		}
	}
	if a.Known != nil {
		known, err := a.Known(ctx, writer)
		if err != nil {
			return false, err
		}
		if !known {
			result.Screened++
			if opts.OnScreened != nil {
				opts.OnScreened(writer)
			}
			return false, nil
		}
	}
	return true, nil
}

// syncRepo imports a writer's new deliveries by ops from its mirror, or from
// a full snapshot when history is unavailable. It returns the revision
// reached.
func (c *Client) syncRepo(ctx context.Context, w spaces.Writer, since syntax.TID, opts SyncOptions, result *SyncResult) (syntax.TID, error) {
	box := c.cfg.Mailbox
	if since != "" {
		base, err := c.cfg.Mirrors.LoadMirror(ctx, box, w.Repo)
		if err != nil {
			return "", err
		}
		if base != nil && base.Rev == since {
			delta, err := c.ad.repoDelta(ctx, box, w.Repo, base.baseline())
			switch {
			case err == nil:
				for _, ch := range delta.Changes {
					if err := c.importDelivery(ctx, w.Repo, ch.Collection, ch.RKey, ch.CID, nil, opts, result); err != nil {
						return "", err
					}
				}
				if delta.Commit.Rev < w.RepoRev {
					return "", &Error{Code: CodeRepoBehindAnnouncement}
				}
				if err := c.cfg.Mirrors.SaveMirror(ctx, box, w.Repo, mirrorOf(delta.Baseline)); err != nil {
					return "", err
				}
				return delta.Commit.Rev, nil
			case !errors.Is(err, spaces.ErrRepoHistoryUnavailable):
				return "", err
			}
		}
	}
	snap, err := c.ad.repoSnapshot(ctx, box, w.Repo)
	if errors.Is(err, errRepoNotFound) {
		return w.RepoRev, nil
	}
	if err != nil {
		return "", err
	}
	if snap.Commit.Rev < w.RepoRev {
		return "", &Error{Code: CodeRepoBehindAnnouncement}
	}
	for _, r := range snap.Records {
		if r.Collection.String() != collDelivery {
			continue
		}
		value, err := atdata.UnmarshalCBOR(r.Bytes)
		if err != nil {
			// The record decodes for Spaces but is not Atmail data.
			c.reject(fmt.Sprintf("%s/%s/%s/%s", box, w.Repo, r.Collection, r.RKey), err, opts, result)
			continue
		}
		if err := c.importDelivery(ctx, w.Repo, r.Collection, r.RKey, r.CID, value, opts, result); err != nil {
			return "", err
		}
	}
	if err := c.cfg.Mirrors.SaveMirror(ctx, box, w.Repo, mirrorOf(snap.Baseline())); err != nil {
		return "", err
	}
	return snap.Commit.Rev, nil
}

func (c *Client) reject(uri string, err error, opts SyncOptions, result *SyncResult) {
	result.Rejected++
	if opts.OnRejected != nil {
		opts.OnRejected(uri, err)
	}
}

// importDelivery imports one delivery record. value is nil when the record
// must be fetched.
func (c *Client) importDelivery(ctx context.Context, writer syntax.DID, coll syntax.NSID, rkey syntax.RecordKey, cid syntax.CID, value map[string]any, opts SyncOptions, result *SyncResult) error {
	if coll.String() != collDelivery || cid == "" {
		return nil
	}
	uri := fmt.Sprintf("%s/%s/%s/%s", c.cfg.Mailbox, writer, coll, rkey)
	src := &AuthenticatedDelivery{URI: uri, CID: cid, Value: value}
	if value == nil {
		got, err := c.ad.getDelivery(ctx, uri)
		if CodeOf(err) == CodeDeliveryNotFound {
			result.Unavailable++
			return nil
		}
		if err != nil {
			return err
		}
		src = got
	}
	if src.URI != uri {
		c.reject(uri, &Error{Code: CodeDeliveryURIMismatch}, opts, result)
		return nil
	}
	candidate, err := inspectDelivery(src, importOptions{
		owner: c.store.OwnerDID, mailbox: c.cfg.Mailbox, limits: c.cfg.Limits,
		receivedAt: c.cfg.Now(), read: opts.Read, labels: opts.Labels,
	})
	if err != nil {
		c.reject(uri, err, opts, result)
		return nil
	}
	got, err := c.retain(ctx, candidate)
	if CodeOf(err) == CodeWriteConflict {
		// Another importer or a deletion raced this one. Read again once.
		got, err = c.retain(ctx, candidate)
	}
	if err != nil {
		return err
	}
	switch got.Status {
	case Received:
		result.Received++
	case Duplicate:
		result.Duplicates++
	case AlreadyDeleted:
		result.AlreadyDeleted++
	}
	return nil
}
