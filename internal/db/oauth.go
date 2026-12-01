package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ---- OAuth (docs/0008-m4-plan.md §5) ----
//
// These methods store values that internal/auth sealed. The database never
// sees a token or a key in clear.

// SaveOAuthSession stores sealed session data.
func (d *DB) SaveOAuthSession(ctx context.Context, did, sessionID string, data []byte) error {
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO oauth_sessions (did, session_id, data, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (did, session_id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`,
		did, sessionID, data, d.now().Unix())
	return err
}

// OAuthSession returns sealed session data, or nil when none is stored.
func (d *DB) OAuthSession(ctx context.Context, did, sessionID string) ([]byte, error) {
	var data []byte
	err := d.sql.QueryRowContext(ctx, `SELECT data FROM oauth_sessions WHERE did = ? AND session_id = ?`, did, sessionID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return data, err
}

// DeleteOAuthSession deletes a session.
func (d *DB) DeleteOAuthSession(ctx context.Context, did, sessionID string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM oauth_sessions WHERE did = ? AND session_id = ?`, did, sessionID)
	return err
}

// SaveOAuthRequest stores a sealed sign-in in progress.
func (d *DB) SaveOAuthRequest(ctx context.Context, state string, data []byte, expires time.Time) error {
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO oauth_requests (state, data, expires_at) VALUES (?, ?, ?)
		ON CONFLICT (state) DO UPDATE SET data = excluded.data, expires_at = excluded.expires_at`,
		state, data, expires.Unix())
	return err
}

// OAuthRequest returns a sealed sign-in that has not expired, or nil.
func (d *DB) OAuthRequest(ctx context.Context, state string) ([]byte, error) {
	var data []byte
	err := d.sql.QueryRowContext(ctx, `SELECT data FROM oauth_requests WHERE state = ? AND expires_at > ?`, state, d.now().Unix()).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return data, err
}

// DeleteOAuthRequest deletes a sign-in and every expired one.
func (d *DB) DeleteOAuthRequest(ctx context.Context, state string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM oauth_requests WHERE state = ? OR expires_at <= ?`, state, d.now().Unix())
	return err
}

// LatestOAuthSession returns the session ID saved last for did, or "".
func (d *DB) LatestOAuthSession(ctx context.Context, did string) (string, error) {
	var id string
	err := d.sql.QueryRowContext(ctx, `SELECT session_id FROM oauth_sessions WHERE did = ? ORDER BY updated_at DESC, session_id LIMIT 1`, did).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// WebSession is a browser session.
type WebSession struct {
	DID            string
	OAuthSessionID string
}

// CreateWebSession stores a browser session under the hash of its cookie.
func (d *DB) CreateWebSession(ctx context.Context, idHash []byte, s WebSession, expires time.Time) error {
	_, err := d.sql.ExecContext(ctx, `INSERT INTO web_sessions (id_hash, did, oauth_session_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		idHash, s.DID, s.OAuthSessionID, d.now().Unix(), expires.Unix())
	return err
}

// WebSessionByHash returns a browser session that has not expired, or nil.
func (d *DB) WebSessionByHash(ctx context.Context, idHash []byte) (*WebSession, error) {
	var s WebSession
	err := d.sql.QueryRowContext(ctx, `SELECT did, oauth_session_id FROM web_sessions WHERE id_hash = ? AND expires_at > ?`, idHash, d.now().Unix()).Scan(&s.DID, &s.OAuthSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &s, err
}

// DeleteWebSession deletes a browser session and every expired one.
func (d *DB) DeleteWebSession(ctx context.Context, idHash []byte) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM web_sessions WHERE id_hash = ? OR expires_at <= ?`, idHash, d.now().Unix())
	return err
}

// DeleteWebSessionsFor deletes the browser sessions of one OAuth session.
func (d *DB) DeleteWebSessionsFor(ctx context.Context, did, oauthSessionID string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM web_sessions WHERE did = ? AND oauth_session_id = ?`, did, oauthSessionID)
	return err
}
