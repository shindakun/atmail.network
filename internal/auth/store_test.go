package auth

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"

	"github.com/shindakun/atmail.network/internal/db"
)

func testStore(t *testing.T) (*Store, *db.DB) {
	t.Helper()
	database, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return NewStore(database, testSealer(t, 7)), database
}

func TestStoreSessions(t *testing.T) {
	ctx := context.Background()
	s, database := testStore(t)
	data := oauth.ClientSessionData{AccountDID: "did:web:a.test", SessionID: "s1", AccessToken: "access-secret", RefreshToken: "refresh-secret", DPoPPrivateKeyMultibase: "z-key-secret"}
	if err := s.SaveSession(ctx, data); err != nil {
		t.Fatal(err)
	}
	raw, _ := database.OAuthSession(ctx, "did:web:a.test", "s1")
	for _, secret := range []string{"access-secret", "refresh-secret", "z-key-secret"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("%s stored in clear", secret)
		}
	}
	got, err := s.GetSession(ctx, "did:web:a.test", "s1")
	if err != nil || got.AccessToken != "access-secret" || got.DPoPPrivateKeyMultibase != "z-key-secret" {
		t.Fatalf("get: %+v, %v", got, err)
	}
	// A row copied under another session ID does not open.
	if err := database.SaveOAuthSession(ctx, "did:web:a.test", "s2", raw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(ctx, "did:web:a.test", "s2"); err == nil {
		t.Fatal("a copied row opened")
	}
	if err := s.DeleteSession(ctx, "did:web:a.test", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(ctx, "did:web:a.test", "s1"); err == nil {
		t.Fatal("deleted session loaded")
	}
}

func TestStoreAuthRequests(t *testing.T) {
	ctx := context.Background()
	s, _ := testStore(t)
	info := oauth.AuthRequestData{State: "st", PKCEVerifier: "verifier-secret"}
	if err := s.SaveAuthRequestInfo(ctx, info); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetAuthRequestInfo(ctx, "st")
	if err != nil || got.PKCEVerifier != "verifier-secret" {
		t.Fatalf("get: %+v, %v", got, err)
	}
	if err := s.DeleteAuthRequestInfo(ctx, "st"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAuthRequestInfo(ctx, "st"); err == nil {
		t.Fatal("deleted request loaded")
	}
	// A request saved more than RequestLifetime ago has expired.
	s.now = func() time.Time { return time.Now().Add(-RequestLifetime - time.Minute) }
	if err := s.SaveAuthRequestInfo(ctx, oauth.AuthRequestData{State: "old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAuthRequestInfo(ctx, "old"); err == nil {
		t.Fatal("expired request loaded")
	}
}
