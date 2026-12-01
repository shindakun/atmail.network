package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	_ "github.com/glebarez/go-sqlite" // Registers the cgo-free "sqlite" driver.

	"github.com/shindakun/atmail.network/atmail"
)

// DB is the atmaild database.
type DB struct {
	sql *sql.DB
	now func() time.Time
}

// Open opens the database at path, creating it if needed, and applies the
// migrations.
func Open(ctx context.Context, path string) (*DB, error) {
	s, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One writer at a time keeps SQLite's locking simple.
	s.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON", "PRAGMA busy_timeout=5000"} {
		if _, err := s.ExecContext(ctx, pragma); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("db: %s: %w", pragma, err)
		}
	}
	if err := Apply(ctx, s); err != nil {
		_ = s.Close()
		return nil, err
	}
	return &DB{sql: s, now: time.Now}, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

// ---- Accounts ----

// Account is one operated account.
type Account struct {
	ID      string
	DID     syntax.DID
	Mailbox syntax.SpaceRef // empty until an OAuth account finishes setup
	Store   syntax.SpaceRef // empty until an OAuth account finishes setup
	Handle  string
	Mode    string // AccountDev or AccountOAuth; PutAccount writes AccountDev when empty
	Status  string // AccountActive, AccountSignedOut, or AccountMailboxDeleted
}

// Account modes and statuses.
const (
	AccountDev            = "dev"
	AccountOAuth          = "oauth"
	AccountActive         = "active"
	AccountSignedOut      = "signed_out"
	AccountMailboxDeleted = "mailbox_deleted"
)

// PutAccount records an account, or updates it by ID.
func (d *DB) PutAccount(ctx context.Context, a Account) error {
	if a.Mode == "" {
		a.Mode = AccountDev
	}
	if a.Status == "" {
		a.Status = AccountActive
	}
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO accounts (id, did, mailbox, store, handle, mode, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET did = excluded.did, mailbox = excluded.mailbox, store = excluded.store,
			handle = excluded.handle, mode = excluded.mode, status = excluded.status`,
		a.ID, a.DID.String(), a.Mailbox.String(), a.Store.String(), a.Handle, a.Mode, a.Status, d.now().Unix())
	return err
}

const accountColumns = `id, did, mailbox, store, handle, mode, status`

func scanAccount(row interface{ Scan(...any) error }) (*Account, error) {
	var a Account
	var did, mailbox, store string
	if err := row.Scan(&a.ID, &did, &mailbox, &store, &a.Handle, &a.Mode, &a.Status); err != nil {
		return nil, err
	}
	a.DID, a.Mailbox, a.Store = syntax.DID(did), syntax.SpaceRef(mailbox), syntax.SpaceRef(store)
	return &a, nil
}

// AccountByDID returns the account for did, or nil.
func (d *DB) AccountByDID(ctx context.Context, did syntax.DID) (*Account, error) {
	a, err := scanAccount(d.sql.QueryRowContext(ctx, `SELECT `+accountColumns+` FROM accounts WHERE did = ?`, did.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// Accounts returns the accounts in mode with status, ordered by ID.
func (d *DB) Accounts(ctx context.Context, mode, status string) ([]Account, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+accountColumns+` FROM accounts WHERE mode = ? AND status = ? ORDER BY id`, mode, status)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// ---- Senders ----

// Sender statuses.
const (
	SenderKnown    = "known"
	SenderBlocked  = "blocked"
	SenderScreened = "screened"
)

// SenderStatus returns a sender's status for an account, or "" when none is
// recorded.
func (d *DB) SenderStatus(ctx context.Context, account string, did syntax.DID) (string, error) {
	var status string
	err := d.sql.QueryRowContext(ctx, `SELECT status FROM senders WHERE account = ? AND did = ?`, account, did.String()).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

// SetSender records a sender's status for an account.
func (d *DB) SetSender(ctx context.Context, account string, did syntax.DID, status string) error {
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO senders (account, did, status, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (account, did) DO UPDATE SET status = excluded.status, updated_at = excluded.updated_at`,
		account, did.String(), status, d.now().Unix())
	return err
}

// ---- Sync progress and mirrors ----

// Progress implements atmail.MailboxProgressStore and atmail.MirrorStore.
type Progress struct{ db *DB }

// Progress returns the sync stores.
func (d *DB) Progress() *Progress { return &Progress{db: d} }

// LoadProgress implements atmail.MailboxProgressStore.
func (p *Progress) LoadProgress(ctx context.Context, mailbox syntax.SpaceRef) (*atmail.MailboxProgress, error) {
	var raw string
	err := p.db.sql.QueryRowContext(ctx, `SELECT progress FROM mailbox_progress WHERE mailbox = ?`, mailbox.String()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out atmail.MailboxProgress
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("db: progress for %s: %w", mailbox, err)
	}
	return &out, nil
}

// SaveProgress implements atmail.MailboxProgressStore.
func (p *Progress) SaveProgress(ctx context.Context, mp *atmail.MailboxProgress) error {
	raw, err := json.Marshal(mp)
	if err != nil {
		return err
	}
	_, err = p.db.sql.ExecContext(ctx, `
		INSERT INTO mailbox_progress (mailbox, progress, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (mailbox) DO UPDATE SET progress = excluded.progress, updated_at = excluded.updated_at`,
		mp.Mailbox.String(), string(raw), p.db.now().Unix())
	return err
}

// LoadMirror implements atmail.MirrorStore.
func (p *Progress) LoadMirror(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID) (*atmail.Mirror, error) {
	var raw string
	err := p.db.sql.QueryRowContext(ctx, `SELECT baseline FROM repo_mirrors WHERE mailbox = ? AND writer = ?`, mailbox.String(), writer.String()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out atmail.Mirror
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("db: mirror for %s: %w", writer, err)
	}
	return &out, nil
}

// SaveMirror implements atmail.MirrorStore.
func (p *Progress) SaveMirror(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID, b *atmail.Mirror) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = p.db.sql.ExecContext(ctx, `
		INSERT INTO repo_mirrors (mailbox, writer, baseline, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (mailbox, writer) DO UPDATE SET baseline = excluded.baseline, updated_at = excluded.updated_at`,
		mailbox.String(), writer.String(), string(raw), p.db.now().Unix())
	return err
}

// ---- Send requests ----

// Send request states.
const (
	StateSending = "sending"
	StateSent    = "sent"
	StateFailed  = "failed"
)

// SendRequest is one browser send request.
type SendRequest struct {
	Account     string
	ID          string
	Fingerprint string
	Input       string
	State       string
	RecordKey   string
	Error       string
	Checkpoint  *atmail.SendCheckpoint
	UpdatedAt   time.Time
}

// ErrConflict reports a request ID that belongs to a different input.
var ErrConflict = errors.New("db: send request ID belongs to a different message")

// CreateRequest records a new request, or returns the existing one with the
// same ID. created is false for an existing request. A different fingerprint
// is ErrConflict.
func (d *DB) CreateRequest(ctx context.Context, r SendRequest) (got *SendRequest, created bool, err error) {
	res, err := d.sql.ExecContext(ctx, `
		INSERT INTO send_requests (account, id, fingerprint, input, state, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (account, id) DO NOTHING`,
		r.Account, r.ID, r.Fingerprint, r.Input, StateSending, d.now().Unix())
	if err != nil {
		return nil, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	got, err = d.Request(ctx, r.Account, r.ID)
	if err != nil {
		return nil, false, err
	}
	if got.Fingerprint != r.Fingerprint {
		return nil, false, ErrConflict
	}
	return got, n == 1, nil
}

// Request returns a request, or sql.ErrNoRows.
func (d *DB) Request(ctx context.Context, account, id string) (*SendRequest, error) {
	r := &SendRequest{Account: account, ID: id}
	var recordKey, errText, checkpoint sql.NullString
	var updated int64
	err := d.sql.QueryRowContext(ctx, `
		SELECT fingerprint, input, state, record_key, error, checkpoint, updated_at
		FROM send_requests WHERE account = ? AND id = ?`, account, id).
		Scan(&r.Fingerprint, &r.Input, &r.State, &recordKey, &errText, &checkpoint, &updated)
	if err != nil {
		return nil, err
	}
	r.RecordKey, r.Error, r.UpdatedAt = recordKey.String, errText.String, time.Unix(updated, 0)
	if checkpoint.Valid {
		r.Checkpoint = &atmail.SendCheckpoint{}
		if err := json.Unmarshal([]byte(checkpoint.String), r.Checkpoint); err != nil {
			return nil, fmt.Errorf("db: checkpoint of %s: %w", id, err)
		}
	}
	return r, nil
}

// UpdateRequest saves a request's state, result, and checkpoint.
func (d *DB) UpdateRequest(ctx context.Context, r *SendRequest) error {
	var checkpoint any
	if r.Checkpoint != nil {
		raw, err := json.Marshal(r.Checkpoint)
		if err != nil {
			return err
		}
		checkpoint = string(raw)
	}
	nullable := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	_, err := d.sql.ExecContext(ctx, `
		UPDATE send_requests SET state = ?, record_key = ?, error = ?, checkpoint = ?, updated_at = ?
		WHERE account = ? AND id = ?`,
		r.State, nullable(r.RecordKey), nullable(r.Error), checkpoint, d.now().Unix(), r.Account, r.ID)
	return err
}

// CountRequests returns how many send requests an account has.
func (d *DB) CountRequests(ctx context.Context, account string) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM send_requests WHERE account = ?`, account).Scan(&n)
	return n, err
}

// ExpireRequests deletes requests unchanged for longer than age. Deletion
// ends a send; it never publishes (design §9.2).
func (d *DB) ExpireRequests(ctx context.Context, age time.Duration) (int64, error) {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM send_requests WHERE updated_at < ?`, d.now().Add(-age).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
