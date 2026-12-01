// Command e2eoauth signs in with atproto OAuth and runs every Atmail wire
// call on the OAuth session, for the e2e suite (docs/0008-m4-plan.md §7
// step 1). It reads one JSON request on stdin:
//
//	{"authServer": "https://pds-a.test", "identifier": "<did>",
//	 "password": "...", "caFile": "/pki/ca.pem", "allowPrivate": true,
//	 "to": "<recipient did>", "scopes": [...]}
//
// It prints {"scopes", "steps": [{"step", "ok", "error"}], "deliveries"}
// and exits 0 when every step passes, else 1.
//
// With "authorizeURL" set, it only signs in and consents on that page, and
// prints {"query": "<callback query>"}, for atmaild's own sign-in.
package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/internal/auth"
	"github.com/shindakun/atmail.network/internal/oauthtest"
	"github.com/shindakun/atmail.network/internal/safehttp"
)

type request struct {
	AuthServer   string   `json:"authServer"`
	Identifier   string   `json:"identifier"`
	Password     string   `json:"password"`
	CAFile       string   `json:"caFile"`
	AllowPrivate bool     `json:"allowPrivate"`
	To           string   `json:"to"`
	Scopes       []string `json:"scopes"`
	AuthorizeURL string   `json:"authorizeURL"`
}

type step struct {
	Step  string `json:"step"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type lastCheckpoint struct{ cp *atmail.SendCheckpoint }

func (l *lastCheckpoint) SaveCheckpoint(_ context.Context, cp *atmail.SendCheckpoint) error {
	l.cp = cp
	return nil
}

func main() {
	res, err := run(os.Stdin)
	if err != nil {
		res["error"] = err.Error()
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	if err != nil {
		os.Exit(1)
	}
}

func run(in io.Reader) (map[string]any, error) {
	res := map[string]any{}
	var req request
	if err := json.NewDecoder(in).Decode(&req); err != nil {
		return res, fmt.Errorf("input: %w", err)
	}
	net := atmail.NetworkConfig{AllowPrivate: req.AllowPrivate}
	if req.CAFile != "" {
		pem, err := os.ReadFile(req.CAFile)
		if err != nil {
			return res, err
		}
		net.RootCAs = x509.NewCertPool()
		if !net.RootCAs.AppendCertsFromPEM(pem) {
			return res, errors.New("caFile holds no certificates")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client := safehttp.NewClient(safehttp.Config{AllowPrivate: net.AllowPrivate, RootCAs: net.RootCAs})
	if req.AuthorizeURL != "" {
		q, err := oauthtest.Approve(ctx, client, req.AuthorizeURL, req.Identifier, req.Password)
		if err != nil {
			return res, err
		}
		res["query"] = q.Encode()
		return res, nil
	}

	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = auth.Scopes
	}
	cfg := oauth.NewLocalhostConfig("http://127.0.0.1:4173/auth/callback", scopes)
	app := oauth.NewClientApp(&cfg, oauth.NewMemStore())
	app.Client = client
	app.Resolver.Client = client
	app.Dir = &identity.BaseDirectory{HTTPClient: *client, SkipHandleVerification: true}

	authURL, err := app.StartAuthFlow(ctx, req.AuthServer)
	if err != nil {
		return res, fmt.Errorf("start auth flow: %w", err)
	}
	params, err := oauthtest.Approve(ctx, client, authURL, req.Identifier, req.Password)
	if err != nil {
		return res, err
	}
	data, err := app.ProcessCallback(ctx, params)
	if err != nil {
		return res, fmt.Errorf("callback: %w", err)
	}
	res["scopes"] = data.Scopes
	cs, err := app.ResumeSession(ctx, data.AccountDID, data.SessionID)
	if err != nil {
		return res, err
	}
	session, err := auth.NewSession(cs, client)
	if err != nil {
		return res, err
	}

	var steps []step
	failed := false
	record := func(name string, err error) bool {
		s := step{Step: name, OK: err == nil}
		if err != nil {
			s.Error, failed = err.Error(), true
		}
		steps = append(steps, s)
		res["steps"] = steps
		return err == nil
	}

	var mailbox, store string
	if !record("createSpace mailbox", xrpc(ctx, session, "com.atproto.space.createSpace", map[string]any{
		"spaceType": "network.atmail.mailbox", "skey": "self",
		"policy": map[string]any{"$type": "com.atproto.memberspace.policy", "publicWrite": true},
	}, &struct{ Space *string }{&mailbox})) {
		return res, errors.New("a step failed")
	}
	if !record("createSpace store", xrpc(ctx, session, "com.atproto.space.createSpace", map[string]any{
		"spaceType": "network.atmail.store", "skey": "self",
		"policy": map[string]any{"$type": "com.atproto.personalspace.policy"},
	}, &struct{ Space *string }{&store})) {
		return res, errors.New("a step failed")
	}
	record("putRecord declaration", xrpc(ctx, session, "com.atproto.repo.putRecord", map[string]any{
		"repo": session.DID().String(), "collection": "network.atmail.declaration", "rkey": "self",
		"record":   map[string]any{"$type": "network.atmail.declaration", "versions": []int{1}, "mailbox": mailbox},
		"validate": false,
	}, nil))

	checkpoints := &lastCheckpoint{}
	mail, err := atmail.New(atmail.Config{
		Session: session, Mailbox: syntax.SpaceRef(mailbox), Store: syntax.SpaceRef(store),
		Network: net, Checkpoints: checkpoints,
	})
	if err != nil {
		return res, err
	}
	_, err = mail.Send(ctx, atmail.ComposeInput{
		To: []string{req.To}, Subject: "OAuth", Text: "Sent on an OAuth session",
		Attachments: []atmail.AttachmentInput{{Name: "a.txt", MimeType: "text/plain", Bytes: []byte("attachment")}},
	}, atmail.SendOptions{})
	if record("send with attachment", err) {
		deliveries := map[string]string{}
		for _, d := range checkpoints.cp.Prepared.Deliveries {
			deliveries[d.Recipient.DID.String()] = d.URI
		}
		res["deliveries"] = deliveries
	}
	_, err = mail.SyncMailbox(ctx, atmail.SyncOptions{})
	record("sync own mailbox", err)
	_, err = mail.ListMail(ctx, atmail.ListMailOptions{})
	record("list own store", err)

	if failed {
		return res, errors.New("a step failed")
	}
	return res, nil
}

// xrpc posts body to the session's PDS and decodes the response into out.
func xrpc(ctx context.Context, s *auth.Session, method string, body, out any) error {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://pds.invalid/xrpc/"+method, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d: %s", method, resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
