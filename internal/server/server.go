// Package server is the atmaild HTTP API, version 0. It matches the demo's
// examples/webapp/server.ts and backend.ts, so the demo UI and demo.test.ts
// run against atmaild unchanged (docs/0005-m3-plan.md §4).
package server

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/internal/db"
)

// Mail is what the server needs from an account's atmail.Client.
type Mail interface {
	Send(ctx context.Context, in atmail.ComposeInput, opts atmail.SendOptions) (*atmail.SentMessage, error)
	Reply(ctx context.Context, key string, in atmail.ComposeInput, opts atmail.SendOptions) (*atmail.SentMessage, error)
	ResumeSend(ctx context.Context, cp *atmail.SendCheckpoint, opts atmail.SendOptions) (*atmail.SentMessage, error)
	SyncMailbox(ctx context.Context, opts atmail.SyncOptions) (*atmail.SyncResult, error)
	ListMail(ctx context.Context, opts atmail.ListMailOptions) (*atmail.MailPage, error)
	GetMail(ctx context.Context, key string) (*atmail.PairSnapshot, error)
}

// Account is the public part of an account, as the API shows it.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	DID  string `json:"did"`
	PDS  string `json:"pds"`
	// Handle and Setup appear in OAuth mode. Setup is true until the
	// account has a mailbox, a store, and a declaration.
	Handle string `json:"handle,omitempty"`
	Setup  bool   `json:"setup,omitempty"`
}

// Authenticator signs users in. Config.Auth set means OAuth mode
// (docs/0008-m4-plan.md §4.4). Secrets are browser session cookies.
type Authenticator interface {
	// Start returns the authorization URL for a handle, DID, or PDS URL.
	Start(ctx context.Context, identifier string) (string, error)
	// Finish completes a callback and returns a new browser session.
	Finish(ctx context.Context, query url.Values) (secret []byte, err error)
	// Profile returns the profile of a browser session, or nil.
	Profile(ctx context.Context, secret []byte) (*Profile, error)
	// Logout ends the browser session and its OAuth session.
	Logout(ctx context.Context, secret []byte) error
	// Setup creates what p's account is missing and returns the new profile.
	Setup(ctx context.Context, p *Profile) (*Profile, error)
	// Resolve turns a handle or DID into a verified DID.
	Resolve(ctx context.Context, identifier string) (syntax.DID, error)
	// ClientMetadata and JWKS return nil for a loopback client.
	ClientMetadata() any
	JWKS() any
}

// Profile is one operated account.
type Profile struct {
	Account Account
	Mail    Mail

	syncMu  sync.Mutex
	syncing *syncCall
	sendMu  sync.Mutex
}

type syncCall struct {
	done chan struct{}
	err  error
}

// Config sets up a Server.
type Config struct {
	// Origin is the browser origin, for example http://127.0.0.1:4173.
	Origin *url.URL
	// UI is the directory of the built UI: index.html, app.js, styles.css.
	UI string
	DB *db.DB
	// Logger receives operational logs. They carry no mail content.
	Logger *slog.Logger
	// Auth, when set, runs OAuth mode.
	Auth Authenticator
	// LogErrors adds error text to logs. Error text can name Bcc
	// recipients, so only test networks set it (design §9.3).
	LogErrors bool
}

// Server serves the API and the UI.
type Server struct {
	cfg            Config
	instance       string
	allowedHosts   map[string]bool
	allowedOrigins map[string]bool

	mu       sync.RWMutex
	profiles []*Profile
	ready    bool
	failure  string
	jobs     sync.WaitGroup
}

// The CSP the demo sends.
const csp = "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

// Messages the demo shows. demo.test.ts checks statuses, not texts; the texts
// match anyway so the UI reads the same.
const (
	msgPaused      = "Sending paused. Retry continues this message without starting another send."
	msgUnreachable = "Could not reach the mailbox. Try refreshing."
	msgBadSend     = "Choose a recipient and enter a message (up to 32,000 characters)"
	maxJobs        = 1000
	maxBody        = 128 * 1024
)

// New returns a Server. instance identifies this process to the UI.
func New(cfg Config, instance string) *Server {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	hosts := map[string]bool{cfg.Origin.Host: true}
	if cfg.Origin.Scheme == "http" {
		port := cfg.Origin.Port()
		hosts = map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true}
	}
	origins := map[string]bool{}
	for h := range hosts {
		origins[cfg.Origin.Scheme+"://"+h] = true
	}
	return &Server{cfg: cfg, instance: instance, allowedHosts: hosts, allowedOrigins: origins}
}

// SetReady publishes the accounts and marks the server ready.
func (s *Server) SetReady(profiles []*Profile) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.profiles, s.ready = profiles, true
}

// SetFailed marks startup as failed.
func (s *Server) SetFailed(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = msg
}

// Wait blocks until running send jobs finish, for shutdown and tests.
func (s *Server) Wait() { s.jobs.Wait() }

// httpError is an error with a status and a message for the client.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func fail(status int, msg string) error { return &httpError{status: status, msg: msg} }

var routeRE = regexp.MustCompile(`^/api/accounts/([a-z0-9-]+)/(mail|sync|send|sends|setup)(?:/([0-9a-f-]{36})(/resume)?)?$`)

var assets = map[string][2]string{
	"/":           {"index.html", "text/html; charset=utf-8"},
	"/app.js":     {"app.js", "text/javascript; charset=utf-8"},
	"/styles.css": {"styles.css", "text/css; charset=utf-8"},
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", csp)
	if err := s.route(w, r); err != nil {
		var he *httpError
		if errors.As(err, &he) {
			writeJSON(w, he.status, map[string]string{"error": he.msg})
			return
		}
		s.cfg.Logger.Error("request failed", s.errAttrs(err, "path", r.URL.Path)...)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": msgUnreachable})
	}
}

// errAttrs are log attributes for err: its code, and its text when enabled.
func (s *Server) errAttrs(err error, kv ...any) []any {
	kv = append(kv, "code", atmail.CodeOf(err))
	if s.cfg.LogErrors {
		kv = append(kv, "err", err.Error())
	}
	return kv
}

// LogAttrs is errAttrs for callers outside the package.
func (s *Server) LogAttrs(err error, kv ...any) []any { return s.errAttrs(err, kv...) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) error {
	s.mu.RLock()
	ready, failure, profiles := s.ready, s.failure, s.profiles
	s.mu.RUnlock()

	if r.URL.Path == "/health" {
		status := http.StatusServiceUnavailable
		if ready {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]bool{"ready": ready})
		return nil
	}
	if !s.allowedHosts[r.Host] {
		return fail(http.StatusForbidden, "This demo is available on localhost only")
	}
	if r.Method == http.MethodPost && !s.allowedOrigins[r.Header.Get("Origin")] {
		return fail(http.StatusForbidden, "Same-origin requests are required")
	}
	if a, ok := assets[r.URL.Path]; ok && r.Method == http.MethodGet {
		body, err := os.ReadFile(filepath.Join(s.cfg.UI, a[0]))
		if err != nil {
			return fail(http.StatusNotFound, "Not found")
		}
		w.Header().Set("Content-Type", a[1])
		_, _ = w.Write(body)
		return nil
	}
	if s.cfg.Auth != nil {
		if done, err := s.authRoute(w, r); done || err != nil {
			return err
		}
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/bootstrap" {
		accounts := []Account{}
		if ready && s.cfg.Auth == nil {
			for _, p := range profiles {
				accounts = append(accounts, p.Account)
			}
		}
		out := map[string]any{"instance": s.instance, "ready": ready, "accounts": accounts, "auth": "dev"}
		if s.cfg.Auth != nil {
			out["auth"] = "oauth"
			p, err := s.sessionProfile(r)
			if err != nil {
				return err
			}
			if p != nil {
				out["accounts"] = []Account{p.Account}
			}
		}
		if failure != "" {
			out["error"] = failure
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	if !ready {
		if failure == "" {
			failure = "The temporary workspace is starting"
		}
		return fail(http.StatusServiceUnavailable, failure)
	}
	m := routeRE.FindStringSubmatch(r.URL.Path)
	if m == nil {
		return fail(http.StatusNotFound, "Not found")
	}
	account, action, jobID, resume := m[1], m[2], m[3], m[4] != ""
	p, err := s.accountProfile(r, account)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if action == "setup" {
		if r.Method != http.MethodPost || jobID != "" || s.cfg.Auth == nil {
			return fail(http.StatusMethodNotAllowed, "Method not allowed")
		}
		if _, err := readBody(r); err != nil {
			return err
		}
		if p.Account.Setup {
			if p, err = s.cfg.Auth.Setup(ctx, p); err != nil {
				return err
			}
		}
		writeJSON(w, http.StatusOK, p.Account)
		return nil
	}
	if p.Account.Setup {
		return fail(http.StatusConflict, "Finish setting up your mailbox first")
	}
	switch {
	case action == "mail" && r.Method == http.MethodGet && jobID == "":
		view := r.URL.Query().Get("view")
		if view == "" {
			view = "inbox"
		}
		if view != "inbox" && view != "outbox" {
			return fail(http.StatusBadRequest, "Unknown mailbox view")
		}
		page, err := s.list(ctx, p, atmail.MailView(view), r.URL.Query().Get("cursor"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, page)
		return nil
	case action == "sync" && r.Method == http.MethodPost && jobID == "":
		if _, err := readBody(r); err != nil {
			return err
		}
		if err := s.Sync(ctx, p); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"syncedAt": time.Now().UTC().Format("2006-01-02T15:04:05.000Z")})
		return nil
	case action == "send" && r.Method == http.MethodPost && jobID == "":
		body, err := readBody(r)
		if err != nil {
			return err
		}
		job, err := s.send(ctx, p, body)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, job)
		return nil
	case action == "sends" && jobID != "":
		if r.Method == http.MethodGet && !resume {
			req, err := s.request(ctx, p, jobID)
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, jobResult(req))
			return nil
		}
		if r.Method == http.MethodPost && resume {
			if _, err := readBody(r); err != nil {
				return err
			}
			job, err := s.resume(ctx, p, jobID)
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusAccepted, job)
			return nil
		}
	}
	return fail(http.StatusMethodNotAllowed, "Method not allowed")
}

func (s *Server) profile(id string) *Profile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.profiles {
		if p.Account.ID == id {
			return p
		}
	}
	return nil
}

func (s *Server) profileByDID(did string) *Profile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.profiles {
		if p.Account.DID == did {
			return p
		}
	}
	return nil
}

func readBody(r *http.Request) ([]byte, error) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" {
		return nil, fail(http.StatusUnsupportedMediaType, "Expected application/json")
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBody {
		return nil, fail(http.StatusRequestEntityTooLarge, "Message too large")
	}
	if !json.Valid(b) {
		return nil, fail(http.StatusBadRequest, "Invalid JSON")
	}
	return b, nil
}

// ---- Sync ----

// Sync runs one mailbox pass for an account. Concurrent callers share the
// pass in progress, as the demo's syncing promise does.
func (s *Server) Sync(ctx context.Context, p *Profile) error {
	p.syncMu.Lock()
	call := p.syncing
	if call == nil {
		call = &syncCall{done: make(chan struct{})}
		p.syncing = call
		go func() {
			res, err := p.Mail.SyncMailbox(context.WithoutCancel(ctx), atmail.SyncOptions{
				OnRejected: func(uri string, err error) {
					s.cfg.Logger.Warn("delivery rejected", "account", p.Account.ID, "uri", uri, "code", atmail.CodeOf(err))
				},
				OnScreened: func(writer syntax.DID) {
					if s.cfg.DB != nil {
						if err := s.cfg.DB.SetSender(context.Background(), p.Account.ID, writer, db.SenderScreened); err != nil {
							s.cfg.Logger.Error("record screened sender", "account", p.Account.ID, "err", err)
						}
					}
				},
			})
			if err == nil && res.Rejected > 0 {
				s.cfg.Logger.Info("sync", "account", p.Account.ID, "received", res.Received, "rejected", res.Rejected, "screened", res.Screened)
			}
			call.err = err
			p.syncMu.Lock()
			p.syncing = nil
			p.syncMu.Unlock()
			close(call.done)
		}()
	}
	p.syncMu.Unlock()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ---- Listing ----

type messageContent struct {
	Sender    Account   `json:"sender"`
	To        []Account `json:"to"`
	Subject   string    `json:"subject"`
	Text      string    `json:"text"`
	CreatedAt string    `json:"createdAt"`
}

type historyEntry struct {
	Source   string          `json:"source"`
	Content  *messageContent `json:"content,omitempty"`
	SharedBy *Account        `json:"sharedBy,omitempty"`
	Sender   *Account        `json:"sender,omitempty"`
}

type message struct {
	messageContent
	Key       string         `json:"key"`
	Placement string         `json:"placement"`
	History   []historyEntry `json:"history"`
}

type mailPage struct {
	Items  []message `json:"items"`
	Cursor string    `json:"cursor,omitempty"`
}

func (s *Server) person(did string) Account {
	if p := s.profileByDID(did); p != nil {
		return p.Account
	}
	return Account{ID: "", Name: did, DID: did, PDS: ""}
}

func field(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
func text(m map[string]any, k string) string          { v, _ := m[k].(string); return v }
func list(m map[string]any, k string) []any           { v, _ := m[k].([]any); return v }

func (s *Server) content(envelope map[string]any) messageContent {
	c := field(envelope, "contents")
	to := []Account{}
	for _, d := range append(list(c, "to"), list(c, "cc")...) {
		if did, ok := d.(string); ok {
			to = append(to, s.person(did))
		}
	}
	body := field(c, "body")
	t := "This message uses an unsupported body format."
	if text(body, "$type") == "network.atmail.markdown" {
		t = text(body, "text")
	}
	return messageContent{Sender: s.person(text(c, "sender")), To: to, Subject: text(c, "subject"), Text: t, CreatedAt: text(c, "createdAt")}
}

func (s *Server) list(ctx context.Context, p *Profile, view atmail.MailView, cursor string) (*mailPage, error) {
	page, err := p.Mail.ListMail(ctx, atmail.ListMailOptions{View: view, Limit: 50, Cursor: cursor})
	if err != nil {
		return nil, err
	}
	cached := map[string]map[string]any{}
	for _, it := range page.Items {
		cached[it.Mail.RecordKey] = it.Mail.Value
	}
	lookup := func(key string) (map[string]any, error) {
		if v, ok := cached[key]; ok {
			return v, nil
		}
		got, err := p.Mail.GetMail(ctx, key)
		if err != nil {
			return nil, err
		}
		var v map[string]any
		if got != nil {
			v = got.Mail.Value
		}
		cached[key] = v
		return v, nil
	}
	out := &mailPage{Items: []message{}, Cursor: page.Cursor}
	for _, it := range page.Items {
		history, err := atmail.ResolveHistory(it.Mail.Value, lookup)
		if err != nil {
			return nil, err
		}
		msg := message{
			messageContent: s.content(field(it.Mail.Value, "envelope")),
			Key:            it.Mail.RecordKey,
			Placement:      text(it.State.Value, "placement"),
			History:        []historyEntry{},
		}
		for _, h := range history {
			switch h.Source {
			case atmail.HistoryMissing:
				sender := s.person(h.Ref.Sender.String())
				msg.History = append(msg.History, historyEntry{Source: "missing", Sender: &sender})
			case atmail.HistoryContext:
				c := s.content(h.Envelope)
				by := s.person(h.SharedBy.String())
				msg.History = append(msg.History, historyEntry{Source: "context", Content: &c, SharedBy: &by})
			default:
				c := s.content(h.Envelope)
				msg.History = append(msg.History, historyEntry{Source: "stored", Content: &c})
			}
		}
		out.Items = append(out.Items, msg)
	}
	return out, nil
}

// ---- Sends ----

type sendInput struct {
	ID      string   `json:"id"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
	ReplyTo string   `json:"replyTo,omitempty"`
}

type sendJob struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	RecordKey string `json:"recordKey,omitempty"`
	Error     string `json:"error,omitempty"`
}

func jobResult(r *db.SendRequest) sendJob {
	return sendJob{ID: r.ID, State: r.State, RecordKey: r.RecordKey, Error: r.Error}
}

var (
	uuidRE   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	mailKeys = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// jsLen is a string's length in UTF-16 code units, as JavaScript counts it.
func jsLen(s string) int { return len(utf16.Encode([]rune(s))) }

// validateSend checks a send request as backend.ts validateSend does. The ID
// must be a lowercase UUIDv4 (gap G15).
func validateSend(body []byte) (*sendInput, error) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil {
		return nil, fail(http.StatusBadRequest, "Expected a message")
	}
	var in sendInput
	str := func(k string, dst *string) bool {
		v, ok := raw[k]
		return ok && json.Unmarshal(v, dst) == nil
	}
	bad := fail(http.StatusBadRequest, msgBadSend)
	if !str("id", &in.ID) || !uuidRE.MatchString(in.ID) {
		return nil, bad
	}
	if v, ok := raw["to"]; !ok || json.Unmarshal(v, &in.To) != nil || len(in.To) < 1 || len(in.To) > 2 {
		return nil, bad
	}
	if len(in.To) == 2 && in.To[0] == in.To[1] {
		return nil, bad
	}
	if !str("subject", &in.Subject) || jsLen(in.Subject) > 200 {
		return nil, bad
	}
	if !str("text", &in.Text) || strings.TrimSpace(in.Text) == "" || jsLen(in.Text) > 32000 {
		return nil, bad
	}
	if v, ok := raw["replyTo"]; ok {
		if json.Unmarshal(v, &in.ReplyTo) != nil || !mailKeys.MatchString(in.ReplyTo) {
			return nil, bad
		}
	}
	in.Subject = strings.TrimSpace(in.Subject)
	return &in, nil
}

// fingerprint matches JSON.stringify of the validated input.
func fingerprint(in *sendInput) string {
	b, _ := json.Marshal(in)
	return string(b)
}

func (s *Server) send(ctx context.Context, p *Profile, body []byte) (sendJob, error) {
	in, err := validateSend(body)
	if err != nil {
		return sendJob{}, err
	}
	if s.cfg.Auth != nil {
		// Fingerprint the DIDs, so a retry with the same handles is the same job.
		for i, id := range in.To {
			did, err := s.cfg.Auth.Resolve(ctx, id)
			if err != nil {
				return sendJob{}, fail(http.StatusBadRequest, "Could not find "+id)
			}
			if did.String() == p.Account.DID {
				return sendJob{}, fail(http.StatusBadRequest, "Choose a recipient other than yourself")
			}
			in.To[i] = did.String()
		}
		if len(in.To) == 2 && in.To[0] == in.To[1] {
			return sendJob{}, fail(http.StatusBadRequest, msgBadSend)
		}
	} else {
		for _, id := range in.To {
			if id == p.Account.ID || s.profile(id) == nil {
				return sendJob{}, fail(http.StatusBadRequest, "Choose Bob, Carol, or Alice from another account")
			}
		}
	}
	fp := fingerprint(in)
	// One account's send requests are created one at a time, so two equal
	// posts create one job.
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	if existing, err := s.cfg.DB.Request(ctx, p.Account.ID, in.ID); err == nil {
		if existing.Fingerprint != fp {
			return sendJob{}, fail(http.StatusConflict, "This send ID already belongs to a different message")
		}
		return jobResult(existing), nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return sendJob{}, err
	}
	n, err := s.cfg.DB.CountRequests(ctx, p.Account.ID)
	if err != nil {
		return sendJob{}, err
	}
	if n >= maxJobs {
		return sendJob{}, fail(http.StatusConflict, "This demo has reached its send limit. Restart the temporary workspace.")
	}
	if in.ReplyTo != "" {
		parent, err := p.Mail.GetMail(ctx, in.ReplyTo)
		if err != nil {
			return sendJob{}, err
		}
		if parent == nil {
			return sendJob{}, fail(http.StatusNotFound, "The message being replied to was not found")
		}
	}
	req, created, err := s.cfg.DB.CreateRequest(ctx, db.SendRequest{Account: p.Account.ID, ID: in.ID, Fingerprint: fp, Input: fp})
	if errors.Is(err, db.ErrConflict) {
		return sendJob{}, fail(http.StatusConflict, "This send ID already belongs to a different message")
	}
	if err != nil {
		return sendJob{}, err
	}
	// The job owns req once it runs; answer from a copy taken before.
	result := jobResult(req)
	if created {
		s.run(p, req, in)
	}
	return result, nil
}

func (s *Server) request(ctx context.Context, p *Profile, id string) (*db.SendRequest, error) {
	req, err := s.cfg.DB.Request(ctx, p.Account.ID, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fail(http.StatusNotFound, "Send not found")
	}
	return req, err
}

func (s *Server) resume(ctx context.Context, p *Profile, id string) (sendJob, error) {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	req, err := s.request(ctx, p, id)
	if err != nil {
		return sendJob{}, err
	}
	if req.State == db.StateFailed {
		var in sendInput
		if err := json.Unmarshal([]byte(req.Input), &in); err != nil {
			return sendJob{}, err
		}
		req.State, req.Error = db.StateSending, ""
		if err := s.cfg.DB.UpdateRequest(ctx, req); err != nil {
			return sendJob{}, err
		}
		result := jobResult(req)
		s.run(p, req, &in)
		return result, nil
	}
	return jobResult(req), nil
}

// jobCheckpoints saves each checkpoint of one job in its request row.
type jobCheckpoints struct {
	db  *db.DB
	req *db.SendRequest
}

func (j *jobCheckpoints) SaveCheckpoint(ctx context.Context, cp *atmail.SendCheckpoint) error {
	j.req.Checkpoint = cp
	return j.db.UpdateRequest(ctx, j.req)
}

// contextPolicy forwards an ancestor only to recipients who were not its
// sender, To, or Cc, as the demo does.
func contextPolicy(r atmail.Recipient, envelope map[string]any) bool {
	c := field(envelope, "contents")
	if text(c, "sender") == r.DID.String() {
		return false
	}
	for _, d := range append(list(c, "to"), list(c, "cc")...) {
		if d == r.DID.String() {
			return false
		}
	}
	return true
}

// run sends in the background, saving the checkpoint at every step.
func (s *Server) run(p *Profile, req *db.SendRequest, in *sendInput) {
	s.jobs.Add(1)
	go func() {
		defer s.jobs.Done()
		ctx := context.Background()
		cps := &jobCheckpoints{db: s.cfg.DB, req: req}
		opts := atmail.SendOptions{Context: contextPolicy, Checkpoints: cps}
		var res *atmail.SentMessage
		var err error
		switch {
		case req.Checkpoint != nil:
			res, err = p.Mail.ResumeSend(ctx, req.Checkpoint, opts)
		default:
			to := make([]string, len(in.To))
			for i, id := range in.To {
				if s.cfg.Auth != nil {
					to[i] = id
				} else {
					to[i] = s.profile(id).Account.DID
				}
			}
			compose := atmail.ComposeInput{To: to, Subject: in.Subject, Text: in.Text}
			if in.ReplyTo != "" {
				res, err = p.Mail.Reply(ctx, in.ReplyTo, compose, opts)
			} else {
				res, err = p.Mail.Send(ctx, compose, opts)
			}
		}
		if err == nil {
			req.State, req.RecordKey, req.Error, req.Checkpoint = db.StateSent, res.RecordKey, "", nil
		} else {
			var se *atmail.SendError
			if errors.As(err, &se) {
				req.Checkpoint = se.Checkpoint
			}
			req.State, req.Error = db.StateFailed, msgPaused
			s.cfg.Logger.Warn("send paused", s.errAttrs(err, "account", p.Account.ID, "send", req.ID)...)
		}
		if err := s.cfg.DB.UpdateRequest(ctx, req); err != nil {
			s.cfg.Logger.Error("save send", "account", p.Account.ID, "send", req.ID, "err", fmt.Sprint(err))
		}
	}()
}

// ---- OAuth mode ----

// SessionLifetime is the browser session lifetime (docs/0008-m4-plan.md D6).
const SessionLifetime = 30 * 24 * time.Hour

func (s *Server) cookieName() string {
	if s.cfg.Origin.Scheme == "https" {
		return "__Host-atmaild"
	}
	return "atmaild"
}

func (s *Server) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.cfg.Origin.Scheme == "https", SameSite: http.SameSiteLaxMode,
	})
}

// sessionSecret returns the browser session secret, or nil.
func (s *Server) sessionSecret(r *http.Request) []byte {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return nil
	}
	secret, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(secret) != 32 {
		return nil
	}
	return secret
}

// sessionProfile returns the signed-in user's profile, or nil.
func (s *Server) sessionProfile(r *http.Request) (*Profile, error) {
	secret := s.sessionSecret(r)
	if secret == nil {
		return nil, nil
	}
	return s.cfg.Auth.Profile(r.Context(), secret)
}

// accountProfile returns the profile an API path names, for this request.
func (s *Server) accountProfile(r *http.Request, account string) (*Profile, error) {
	if s.cfg.Auth == nil {
		if p := s.profile(account); p != nil {
			return p, nil
		}
		return nil, fail(http.StatusNotFound, "Account not found")
	}
	p, err := s.sessionProfile(r)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fail(http.StatusUnauthorized, "Sign in to continue")
	}
	if p.Account.ID != account {
		return nil, fail(http.StatusNotFound, "Account not found")
	}
	return p, nil
}

// authRoute serves the sign-in routes. done reports a handled request.
func (s *Server) authRoute(w http.ResponseWriter, r *http.Request) (done bool, err error) {
	ctx := r.Context()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/oauth/client-metadata.json":
		if m := s.cfg.Auth.ClientMetadata(); m != nil {
			writeJSON(w, http.StatusOK, m)
			return true, nil
		}
		return true, fail(http.StatusNotFound, "Not found")
	case r.Method == http.MethodGet && r.URL.Path == "/oauth/jwks.json":
		if k := s.cfg.Auth.JWKS(); k != nil {
			writeJSON(w, http.StatusOK, k)
			return true, nil
		}
		return true, fail(http.StatusNotFound, "Not found")
	case r.Method == http.MethodPost && r.URL.Path == "/auth/login":
		body, err := readBody(r)
		if err != nil {
			return true, err
		}
		var in struct {
			Identifier string `json:"identifier"`
		}
		if json.Unmarshal(body, &in) != nil || strings.TrimSpace(in.Identifier) == "" || len(in.Identifier) > 2048 {
			return true, fail(http.StatusBadRequest, "Enter your handle")
		}
		u, err := s.cfg.Auth.Start(ctx, in.Identifier)
		if err != nil {
			s.cfg.Logger.Warn("sign-in start failed", s.errAttrs(err)...)
			return true, fail(http.StatusBadRequest, "Could not start sign-in for that account")
		}
		writeJSON(w, http.StatusOK, map[string]string{"url": u})
		return true, nil
	case r.Method == http.MethodGet && r.URL.Path == "/auth/callback":
		secret, err := s.cfg.Auth.Finish(ctx, r.URL.Query())
		if err != nil {
			s.cfg.Logger.Warn("sign-in callback failed", s.errAttrs(err)...)
			http.Redirect(w, r, "/?signin=failed", http.StatusSeeOther)
			return true, nil
		}
		s.setCookie(w, base64.RawURLEncoding.EncodeToString(secret), int(SessionLifetime/time.Second))
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return true, nil
	case r.Method == http.MethodPost && r.URL.Path == "/auth/logout":
		if _, err := readBody(r); err != nil {
			return true, err
		}
		if secret := s.sessionSecret(r); secret != nil {
			if err := s.cfg.Auth.Logout(ctx, secret); err != nil {
				s.cfg.Logger.Warn("logout", s.errAttrs(err)...)
			}
		}
		s.setCookie(w, "", -1)
		writeJSON(w, http.StatusOK, map[string]any{})
		return true, nil
	}
	return false, nil
}
