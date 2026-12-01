package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/internal/auth"
	"github.com/shindakun/atmail.network/internal/db"
	"github.com/shindakun/atmail.network/internal/server"
)

// oauthAuth is server.Authenticator for OAuth mode (docs/0008-m4-plan.md
// §4.3 to §4.5).
type oauthAuth struct {
	login *auth.Login
	db    *db.DB
	dir   identity.Directory
	net   atmail.NetworkConfig
	log   *slog.Logger

	mu       sync.Mutex
	profiles map[syntax.DID]*server.Profile
}

var _ server.Authenticator = (*oauthAuth)(nil)

func newOAuthAuth(login *auth.Login, database *db.DB, dir identity.Directory, net atmail.NetworkConfig, log *slog.Logger) *oauthAuth {
	return &oauthAuth{login: login, db: database, dir: dir, net: net, log: log, profiles: map[syntax.DID]*server.Profile{}}
}

func hashSecret(secret []byte) []byte {
	sum := sha256.Sum256(secret)
	return sum[:]
}

// newAccountID returns 16 random lowercase base32 characters.
func newAccountID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
}

func (a *oauthAuth) Start(ctx context.Context, identifier string) (string, error) {
	return a.login.Start(ctx, identifier)
}

func (a *oauthAuth) Finish(ctx context.Context, query url.Values) ([]byte, error) {
	data, err := a.login.Finish(ctx, query)
	if err != nil {
		return nil, err
	}
	did := data.AccountDID
	acct, err := a.db.AccountByDID(ctx, did)
	if err != nil {
		return nil, err
	}
	if acct == nil {
		acct = &db.Account{ID: newAccountID(), DID: did, Mode: db.AccountOAuth}
	}
	if acct.Mode != db.AccountOAuth {
		return nil, fmt.Errorf("%s is a dev account", did)
	}
	if ident, err := a.dir.LookupDID(ctx, did); err == nil && ident.Handle != syntax.HandleInvalid {
		acct.Handle = ident.Handle.String()
	}
	acct.Status = db.AccountActive
	session, err := a.login.Session(ctx, did, data.SessionID)
	if err != nil {
		return nil, err
	}
	if acct.Mailbox == "" || acct.Store == "" {
		acct.Mailbox, acct.Store, err = findSpaces(ctx, session)
		if err != nil {
			return nil, err
		}
	}
	if err := a.db.PutAccount(ctx, *acct); err != nil {
		return nil, err
	}
	a.drop(did)
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	err = a.db.CreateWebSession(ctx, hashSecret(secret), db.WebSession{DID: did.String(), OAuthSessionID: data.SessionID}, time.Now().Add(server.SessionLifetime))
	return secret, err
}

func (a *oauthAuth) Profile(ctx context.Context, secret []byte) (*server.Profile, error) {
	ws, err := a.db.WebSessionByHash(ctx, hashSecret(secret))
	if err != nil || ws == nil {
		return nil, err
	}
	return a.profile(ctx, syntax.DID(ws.DID), ws.OAuthSessionID)
}

// profile returns the cached profile for did, or builds it on sessionID.
// A signed-out account has no profile.
func (a *oauthAuth) profile(ctx context.Context, did syntax.DID, sessionID string) (*server.Profile, error) {
	a.mu.Lock()
	p := a.profiles[did]
	a.mu.Unlock()
	if p != nil {
		return p, nil
	}
	acct, err := a.db.AccountByDID(ctx, did)
	if err != nil || acct == nil || acct.Status != db.AccountActive {
		return nil, err
	}
	session, err := a.login.Session(ctx, did, sessionID)
	if err != nil {
		a.log.Warn("resume session", "did", did, "err", err)
		return nil, nil
	}
	name := acct.Handle
	if name == "" {
		name = did.String()
	}
	p = &server.Profile{Account: server.Account{ID: acct.ID, Name: name, DID: did.String(), Handle: acct.Handle, Setup: acct.Mailbox == "" || acct.Store == ""}}
	if p.Account.Setup {
		p.Mail = setupPending{}
	} else {
		client, err := a.client(acct, session)
		if err != nil {
			return nil, err
		}
		p.Mail = signedOutWatch{Mail: knownOnSend{Client: client, db: a.db, account: acct.ID}, a: a, did: did}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cached := a.profiles[did]; cached != nil {
		return cached, nil
	}
	a.profiles[did] = p
	return p, nil
}

func (a *oauthAuth) client(acct *db.Account, session *auth.Session) (*atmail.Client, error) {
	progress := a.db.Progress()
	id := acct.ID
	return atmail.New(atmail.Config{
		Session: session, Mailbox: acct.Mailbox, Store: acct.Store, Network: a.net,
		Progress: progress, Mirrors: progress,
		Admission: atmail.Admission{
			Blocked: func(ctx context.Context, d syntax.DID) (bool, error) {
				st, err := a.db.SenderStatus(ctx, id, d)
				return st == db.SenderBlocked, err
			},
			// Other users on this instance are not known (D5).
			Known: func(ctx context.Context, d syntax.DID) (bool, error) {
				st, err := a.db.SenderStatus(ctx, id, d)
				return st == db.SenderKnown, err
			},
			WriterBudget: 500,
		},
	})
}

func (a *oauthAuth) drop(did syntax.DID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.profiles, did)
}

// signOut marks an account signed out after its PDS refused the session.
func (a *oauthAuth) signOut(did syntax.DID) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a.drop(did)
	acct, err := a.db.AccountByDID(ctx, did)
	if err != nil || acct == nil {
		return
	}
	acct.Status = db.AccountSignedOut
	if err := a.db.PutAccount(ctx, *acct); err != nil {
		a.log.Error("mark signed out", "did", did, "err", err)
		return
	}
	a.log.Info("signed out by the PDS", "did", did)
}

func (a *oauthAuth) Logout(ctx context.Context, secret []byte) error {
	ws, err := a.db.WebSessionByHash(ctx, hashSecret(secret))
	if err != nil || ws == nil {
		return err
	}
	did := syntax.DID(ws.DID)
	a.drop(did)
	return errors.Join(
		a.login.Logout(ctx, did, ws.OAuthSessionID),
		a.db.DeleteWebSessionsFor(ctx, ws.DID, ws.OAuthSessionID),
		a.db.DeleteWebSession(ctx, hashSecret(secret)),
	)
}

func (a *oauthAuth) Setup(ctx context.Context, p *server.Profile) (*server.Profile, error) {
	did := syntax.DID(p.Account.DID)
	sessionID, err := a.db.LatestOAuthSession(ctx, did.String())
	if err != nil {
		return nil, err
	}
	session, err := a.login.Session(ctx, did, sessionID)
	if err != nil {
		return nil, err
	}
	mailbox, store, err := setupSpaces(ctx, session)
	if err != nil {
		return nil, err
	}
	acct, err := a.db.AccountByDID(ctx, did)
	if err != nil || acct == nil {
		return nil, fmt.Errorf("account %s: %w", did, err)
	}
	acct.Mailbox, acct.Store = mailbox, store
	if err := a.db.PutAccount(ctx, *acct); err != nil {
		return nil, err
	}
	a.drop(did)
	return a.profile(ctx, did, sessionID)
}

func (a *oauthAuth) Resolve(ctx context.Context, identifier string) (syntax.DID, error) {
	id, err := syntax.ParseAtIdentifier(strings.TrimPrefix(strings.TrimSpace(identifier), "@"))
	if err != nil {
		return "", err
	}
	if did, err := id.AsDID(); err == nil {
		if _, err := a.dir.LookupDID(ctx, did); err != nil {
			return "", err
		}
		return did, nil
	}
	// LookupHandle checks the DID document's alsoKnownAs (D4).
	ident, err := a.dir.Lookup(ctx, id)
	if err != nil {
		return "", err
	}
	return ident.DID, nil
}

func (a *oauthAuth) ClientMetadata() any {
	if !a.login.Confidential() {
		return nil
	}
	return a.login.ClientMetadata()
}

func (a *oauthAuth) JWKS() any {
	if !a.login.Confidential() {
		return nil
	}
	return a.login.JWKS()
}

// Active returns the profiles of active, set-up OAuth accounts, for polling.
func (a *oauthAuth) Active(ctx context.Context) []*server.Profile {
	accounts, err := a.db.Accounts(ctx, db.AccountOAuth, db.AccountActive)
	if err != nil {
		a.log.Error("list accounts", "err", err)
		return nil
	}
	var out []*server.Profile
	for _, acct := range accounts {
		if acct.Mailbox == "" || acct.Store == "" {
			continue
		}
		sessionID, err := a.db.LatestOAuthSession(ctx, acct.DID.String())
		if err != nil || sessionID == "" {
			continue
		}
		if p, err := a.profile(ctx, acct.DID, sessionID); err == nil && p != nil {
			out = append(out, p)
		}
	}
	return out
}

// signedOutWatch marks the account signed out when a call reports
// auth.ErrSignedOut.
type signedOutWatch struct {
	server.Mail
	a   *oauthAuth
	did syntax.DID
}

func (w signedOutWatch) check(err error) error {
	if errors.Is(err, auth.ErrSignedOut) {
		w.a.signOut(w.did)
	}
	return err
}

func (w signedOutWatch) Send(ctx context.Context, in atmail.ComposeInput, opts atmail.SendOptions) (*atmail.SentMessage, error) {
	r, err := w.Mail.Send(ctx, in, opts)
	return r, w.check(err)
}

func (w signedOutWatch) Reply(ctx context.Context, key string, in atmail.ComposeInput, opts atmail.SendOptions) (*atmail.SentMessage, error) {
	r, err := w.Mail.Reply(ctx, key, in, opts)
	return r, w.check(err)
}

func (w signedOutWatch) ResumeSend(ctx context.Context, cp *atmail.SendCheckpoint, opts atmail.SendOptions) (*atmail.SentMessage, error) {
	r, err := w.Mail.ResumeSend(ctx, cp, opts)
	return r, w.check(err)
}

func (w signedOutWatch) SyncMailbox(ctx context.Context, opts atmail.SyncOptions) (*atmail.SyncResult, error) {
	r, err := w.Mail.SyncMailbox(ctx, opts)
	return r, w.check(err)
}

func (w signedOutWatch) ListMail(ctx context.Context, opts atmail.ListMailOptions) (*atmail.MailPage, error) {
	r, err := w.Mail.ListMail(ctx, opts)
	return r, w.check(err)
}

func (w signedOutWatch) GetMail(ctx context.Context, key string) (*atmail.PairSnapshot, error) {
	r, err := w.Mail.GetMail(ctx, key)
	return r, w.check(err)
}

// setupPending is the Mail of an account without spaces. The server answers
// 409 before it calls any of these.
type setupPending struct{}

var errSetupPending = errors.New("the account has no mailbox yet")

func (setupPending) Send(context.Context, atmail.ComposeInput, atmail.SendOptions) (*atmail.SentMessage, error) {
	return nil, errSetupPending
}

func (setupPending) Reply(context.Context, string, atmail.ComposeInput, atmail.SendOptions) (*atmail.SentMessage, error) {
	return nil, errSetupPending
}

func (setupPending) ResumeSend(context.Context, *atmail.SendCheckpoint, atmail.SendOptions) (*atmail.SentMessage, error) {
	return nil, errSetupPending
}

func (setupPending) SyncMailbox(context.Context, atmail.SyncOptions) (*atmail.SyncResult, error) {
	return nil, errSetupPending
}

func (setupPending) ListMail(context.Context, atmail.ListMailOptions) (*atmail.MailPage, error) {
	return nil, errSetupPending
}

func (setupPending) GetMail(context.Context, string) (*atmail.PairSnapshot, error) {
	return nil, errSetupPending
}

// ---- Spaces on the user's own PDS ----

const (
	mailboxType = syntax.NSID("network.atmail.mailbox")
	storeType   = syntax.NSID("network.atmail.store")
)

// xrpcCall sends one call on the session. body nil means GET with query.
func xrpcCall(ctx context.Context, s *auth.Session, method string, query url.Values, body, out any) (int, error) {
	u := "https://pds.invalid/xrpc/" + method
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var req *http.Request
	var err error
	if body == nil {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	} else {
		raw, _ := json.Marshal(body)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return 0, err
	}
	resp, err := s.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var xe struct{ Error string }
		_ = json.Unmarshal(data, &xe)
		return resp.StatusCode, fmt.Errorf("%s: HTTP %d %s", method, resp.StatusCode, xe.Error)
	}
	if out != nil {
		return resp.StatusCode, json.Unmarshal(data, out)
	}
	return resp.StatusCode, nil
}

// declaredMailbox reads the user's declaration and returns its mailbox, or "".
func declaredMailbox(ctx context.Context, s *auth.Session) (syntax.SpaceRef, error) {
	var rec struct {
		Value struct {
			Mailbox string `json:"mailbox"`
		} `json:"value"`
	}
	status, err := xrpcCall(ctx, s, "com.atproto.repo.getRecord", url.Values{
		"repo": {s.DID().String()}, "collection": {"network.atmail.declaration"}, "rkey": {"self"},
	}, nil, &rec)
	if status == http.StatusBadRequest || status == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	ref, err := syntax.ParseSpaceRef(rec.Value.Mailbox)
	if err != nil || ref.SpaceAuthority() != s.DID() || ref.SpaceType() != mailboxType {
		return "", nil
	}
	return ref, nil
}

func spaceExists(ctx context.Context, s *auth.Session, ref syntax.SpaceRef) (bool, error) {
	status, err := xrpcCall(ctx, s, "com.atproto.space.getSpace", url.Values{"space": {ref.String()}}, nil, nil)
	if status == http.StatusBadRequest || status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// findSpaces returns the user's mailbox and store, or empty refs when either
// is missing.
func findSpaces(ctx context.Context, s *auth.Session) (syntax.SpaceRef, syntax.SpaceRef, error) {
	mailbox, err := declaredMailbox(ctx, s)
	if err != nil || mailbox == "" {
		return "", "", err
	}
	if ok, err := spaceExists(ctx, s, mailbox); err != nil || !ok {
		return "", "", err
	}
	store := syntax.NewSpaceRef(s.DID(), storeType, "self")
	if ok, err := spaceExists(ctx, s, store); err != nil || !ok {
		return "", "", err
	}
	return mailbox, store, nil
}

// setupSpaces creates the missing mailbox, store, and declaration
// (docs/0008-m4-plan.md §4.5). The user consented in the UI.
func setupSpaces(ctx context.Context, s *auth.Session) (syntax.SpaceRef, syntax.SpaceRef, error) {
	mailbox, err := declaredMailbox(ctx, s)
	if err != nil {
		return "", "", err
	}
	if mailbox == "" {
		mailbox = syntax.NewSpaceRef(s.DID(), mailboxType, "self")
	}
	create := func(ref syntax.SpaceRef, policy map[string]any) error {
		ok, err := spaceExists(ctx, s, ref)
		if err != nil || ok {
			return err
		}
		_, err = xrpcCall(ctx, s, "com.atproto.space.createSpace", nil, map[string]any{
			"spaceType": ref.SpaceType().String(), "skey": ref.SpaceKey().String(), "policy": policy,
		}, nil)
		return err
	}
	if err := create(mailbox, map[string]any{"$type": "com.atproto.memberspace.policy", "publicWrite": true}); err != nil {
		return "", "", err
	}
	store := syntax.NewSpaceRef(s.DID(), storeType, "self")
	if err := create(store, map[string]any{"$type": "com.atproto.personalspace.policy"}); err != nil {
		return "", "", err
	}
	_, err = xrpcCall(ctx, s, "com.atproto.repo.putRecord", nil, map[string]any{
		"repo": s.DID().String(), "collection": "network.atmail.declaration", "rkey": "self",
		"record":   map[string]any{"$type": "network.atmail.declaration", "versions": []int{1}, "mailbox": mailbox.String()},
		"validate": false,
	}, nil)
	if err != nil {
		return "", "", err
	}
	return mailbox, store, nil
}
