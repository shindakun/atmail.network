package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/internal/db"
)

// RequestLifetime is how long a sign-in in progress stays valid
// (docs/0008-m4-plan.md D6).
const RequestLifetime = 10 * time.Minute

// Store is an oauth.ClientAuthStore on SQLite. It seals every value.
type Store struct {
	db   *db.DB
	seal *Sealer
	now  func() time.Time
}

// NewStore returns a store on database, sealed with seal.
func NewStore(database *db.DB, seal *Sealer) *Store {
	return &Store{db: database, seal: seal, now: time.Now}
}

var _ oauth.ClientAuthStore = (*Store)(nil)

func sessionRow(did syntax.DID, sessionID string) string { return did.String() + " " + sessionID }

// GetSession returns a stored session.
func (s *Store) GetSession(ctx context.Context, did syntax.DID, sessionID string) (*oauth.ClientSessionData, error) {
	sealed, err := s.db.OAuthSession(ctx, did.String(), sessionID)
	if err != nil {
		return nil, err
	}
	if sealed == nil {
		return nil, fmt.Errorf("auth: no session %s for %s", sessionID, did)
	}
	raw, err := s.seal.Open("oauth_sessions", sessionRow(did, sessionID), sealed)
	if err != nil {
		return nil, err
	}
	var data oauth.ClientSessionData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return &data, nil
}

// SaveSession stores a session.
func (s *Store) SaveSession(ctx context.Context, data oauth.ClientSessionData) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return s.db.SaveOAuthSession(ctx, data.AccountDID.String(), data.SessionID,
		s.seal.Seal("oauth_sessions", sessionRow(data.AccountDID, data.SessionID), raw))
}

// DeleteSession deletes a session.
func (s *Store) DeleteSession(ctx context.Context, did syntax.DID, sessionID string) error {
	return s.db.DeleteOAuthSession(ctx, did.String(), sessionID)
}

// GetAuthRequestInfo returns a sign-in in progress that has not expired.
func (s *Store) GetAuthRequestInfo(ctx context.Context, state string) (*oauth.AuthRequestData, error) {
	sealed, err := s.db.OAuthRequest(ctx, state)
	if err != nil {
		return nil, err
	}
	if sealed == nil {
		return nil, fmt.Errorf("auth: no sign-in in progress for this state")
	}
	raw, err := s.seal.Open("oauth_requests", state, sealed)
	if err != nil {
		return nil, err
	}
	var info oauth.AuthRequestData
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// SaveAuthRequestInfo stores a sign-in in progress for RequestLifetime.
func (s *Store) SaveAuthRequestInfo(ctx context.Context, info oauth.AuthRequestData) error {
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return s.db.SaveOAuthRequest(ctx, info.State, s.seal.Seal("oauth_requests", info.State, raw), s.now().Add(RequestLifetime))
}

// DeleteAuthRequestInfo deletes a sign-in in progress.
func (s *Store) DeleteAuthRequestInfo(ctx context.Context, state string) error {
	return s.db.DeleteOAuthRequest(ctx, state)
}
