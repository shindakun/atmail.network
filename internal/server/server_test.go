package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/internal/conformance"
	"github.com/shindakun/atmail.network/internal/db"
)

const origin = "http://127.0.0.1:4173"

// fakeMail records calls and returns scripted results.
type fakeMail struct {
	mu       sync.Mutex
	sends    []atmail.ComposeInput
	replies  []string
	resumes  int
	failNext bool
	syncs    atomic.Int32
	syncGate chan struct{}
	pairs    []atmail.PairSnapshot
	byKey    map[string]*atmail.PairSnapshot
	listErr  error
	cp       *atmail.SendCheckpoint
}

func (f *fakeMail) result(atmail.ComposeInput) (*atmail.SentMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext {
		f.failNext = false
		return nil, &atmail.SendError{Checkpoint: f.cp, Err: errors.New("lost response")}
	}
	return &atmail.SentMessage{RecordKey: strings.Repeat("a", 64)}, nil
}

func (f *fakeMail) Send(_ context.Context, in atmail.ComposeInput, _ atmail.SendOptions) (*atmail.SentMessage, error) {
	f.mu.Lock()
	f.sends = append(f.sends, in)
	f.mu.Unlock()
	return f.result(in)
}

func (f *fakeMail) Reply(_ context.Context, key string, in atmail.ComposeInput, _ atmail.SendOptions) (*atmail.SentMessage, error) {
	f.mu.Lock()
	f.replies = append(f.replies, key)
	f.mu.Unlock()
	return f.result(in)
}

func (f *fakeMail) ResumeSend(_ context.Context, cp *atmail.SendCheckpoint, _ atmail.SendOptions) (*atmail.SentMessage, error) {
	f.mu.Lock()
	f.resumes++
	f.mu.Unlock()
	if cp == nil {
		return nil, errors.New("no checkpoint")
	}
	return &atmail.SentMessage{RecordKey: strings.Repeat("b", 64)}, nil
}

func (f *fakeMail) SyncMailbox(context.Context, atmail.SyncOptions) (*atmail.SyncResult, error) {
	f.syncs.Add(1)
	if f.syncGate != nil {
		<-f.syncGate
	}
	return &atmail.SyncResult{}, nil
}

func (f *fakeMail) ListMail(context.Context, atmail.ListMailOptions) (*atmail.MailPage, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &atmail.MailPage{Items: f.pairs}, nil
}

func (f *fakeMail) GetMail(_ context.Context, key string) (*atmail.PairSnapshot, error) {
	return f.byKey[key], nil
}

type env struct {
	srv   *Server
	http  *httptest.Server
	alice *fakeMail
	bob   *fakeMail
	db    *db.DB
}

// checkpoint is a realistic checkpoint for failed sends to store.
func checkpoint(t *testing.T) *atmail.SendCheckpoint {
	t.Helper()
	raw, err := conformance.Read("records/envelope.json")
	if err != nil {
		t.Fatal(err)
	}
	e, err := encoding.FromLexJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	c, err := encoding.RecordCID(e)
	if err != nil {
		t.Fatal(err)
	}
	cp := &atmail.SendCheckpoint{Version: 1, Store: "at:space/did:web:alice.test/network.atmail.store/self"}
	cp.Prepared.Envelope, cp.Prepared.EnvelopeCID, cp.Prepared.RecordKey = e, c, "k"
	return cp
}

func setup(t *testing.T, ready bool) *env {
	t.Helper()
	ui := t.TempDir()
	for name, body := range map[string]string{"index.html": "<script src=app.js></script>", "app.js": "1", "styles.css": "a{}"} {
		if err := os.WriteFile(filepath.Join(ui, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	database, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	u, _ := url.Parse(origin)
	srv := New(Config{Origin: u, UI: ui, DB: database}, "inst")
	e := &env{srv: srv, alice: &fakeMail{cp: checkpoint(t)}, bob: &fakeMail{cp: checkpoint(t)}, db: database}
	profiles := []*Profile{
		{Account: Account{ID: "alice", Name: "Alice", DID: "did:web:alice.test", PDS: "pds-a"}, Mail: e.alice},
		{Account: Account{ID: "bob", Name: "Bob", DID: "did:web:bob.test", PDS: "pds-b"}, Mail: e.bob},
	}
	for _, p := range profiles {
		_ = database.PutAccount(context.Background(), db.Account{ID: p.Account.ID, DID: syntax.DID(p.Account.DID), Mailbox: "m", Store: "s"})
	}
	if ready {
		srv.SetReady(profiles)
	}
	e.http = httptest.NewServer(srv)
	t.Cleanup(e.http.Close)
	t.Cleanup(srv.Wait)
	return e
}

// reply is a response's status and headers; do reads and closes the body.
type reply struct {
	StatusCode int
	Header     http.Header
}

// do sends a request with the demo's Host and Origin unless overridden.
func (e *env) do(t *testing.T, method, path, body string, headers map[string]string) (reply, string) {
	t.Helper()
	req, err := http.NewRequest(method, e.http.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "127.0.0.1:4173"
	req.Header.Set("Origin", origin)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
}

func TestHealthAndBootstrap(t *testing.T) {
	e := setup(t, false)
	if r, b := e.do(t, "GET", "/health", "", map[string]string{"Host": "other.example"}); r.StatusCode != 503 || !strings.Contains(b, `"ready":false`) {
		t.Fatalf("health before ready: %d %s", r.StatusCode, b)
	}
	if r, _ := e.do(t, "GET", "/api/accounts/alice/mail", "", nil); r.StatusCode != 503 {
		t.Fatalf("api before ready: %d", r.StatusCode)
	}
	e.srv.SetReady([]*Profile{{Account: Account{ID: "alice", Name: "Alice", DID: "did:web:alice.test", PDS: "pds-a"}, Mail: e.alice}})
	if r, _ := e.do(t, "GET", "/health", "", nil); r.StatusCode != 200 {
		t.Fatalf("health after ready: %d", r.StatusCode)
	}
	r, b := e.do(t, "GET", "/api/bootstrap", "", nil)
	var boot struct {
		Instance string                   `json:"instance"`
		Ready    bool                     `json:"ready"`
		Accounts []map[string]interface{} `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(b), &boot); err != nil || r.StatusCode != 200 || !boot.Ready || boot.Instance != "inst" || len(boot.Accounts) != 1 {
		t.Fatalf("bootstrap %d %s", r.StatusCode, b)
	}
	var keys []string
	for k := range boot.Accounts[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "did,id,name,pds" {
		t.Fatalf("account keys %v", keys)
	}
	for _, h := range []string{"Cache-Control", "X-Content-Type-Options", "Referrer-Policy", "Content-Security-Policy"} {
		if r.Header.Get(h) == "" {
			t.Errorf("missing %s", h)
		}
	}
}

func TestBoundaries(t *testing.T) {
	e := setup(t, true)
	if r, _ := e.do(t, "GET", "/api/bootstrap", "", map[string]string{"Host": "other.example"}); r.StatusCode != 403 {
		t.Fatalf("foreign host: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sync", "{}", map[string]string{"Origin": "https://other.example"}); r.StatusCode != 403 {
		t.Fatalf("foreign origin: %d", r.StatusCode)
	}
	if r, b := e.do(t, "GET", "/", "", nil); r.StatusCode != 200 || !strings.Contains(b, "app.js") || !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("index: %d %s", r.StatusCode, b)
	}
	if r, _ := e.do(t, "GET", "/app.js", "", nil); r.StatusCode != 200 {
		t.Fatalf("app.js: %d", r.StatusCode)
	}
	for path, want := range map[string]int{"/api/accounts/zed/mail": 404, "/api/nothing": 404, "/api/accounts/alice/mail?view=spam": 400} {
		if r, _ := e.do(t, "GET", path, "", nil); r.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, r.StatusCode, want)
		}
	}
	if r, _ := e.do(t, "PUT", "/api/accounts/alice/sync", "{}", nil); r.StatusCode != 405 {
		t.Errorf("PUT: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sync", "{}", map[string]string{"Content-Type": "text/plain"}); r.StatusCode != 415 {
		t.Errorf("content type: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sync", "{", nil); r.StatusCode != 400 {
		t.Errorf("bad JSON: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sync", `"`+strings.Repeat("x", maxBody)+`"`, nil); r.StatusCode != 413 {
		t.Errorf("large body: %d", r.StatusCode)
	}
	e.alice.listErr = errors.New("pds down")
	if r, b := e.do(t, "GET", "/api/accounts/alice/mail", "", nil); r.StatusCode != 502 || !strings.Contains(b, msgUnreachable) {
		t.Errorf("upstream failure: %d %s", r.StatusCode, b)
	}
}

func sendBody(id string, to ...string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "to": to, "subject": " Hello ", "text": "Hi"})
	return string(b)
}

func (e *env) finish(t *testing.T, account, id string) sendJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, b := e.do(t, "GET", "/api/accounts/"+account+"/sends/"+id, "", nil)
		var job sendJob
		_ = json.Unmarshal([]byte(b), &job)
		if job.State != "sending" {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("send %s did not finish", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSend(t *testing.T) {
	e := setup(t, true)
	id := "5d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f"
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := e.do(t, "POST", "/api/accounts/alice/send", sendBody(id, "bob"), nil)
			codes[i] = r.StatusCode
		}()
	}
	wg.Wait()
	if codes[0] != 202 || codes[1] != 202 {
		t.Fatalf("codes %v", codes)
	}
	job := e.finish(t, "alice", id)
	if job.State != "sent" || job.RecordKey == "" {
		t.Fatalf("job %+v", job)
	}
	if n := len(e.alice.sends); n != 1 || e.alice.sends[0].To[0] != "did:web:bob.test" || e.alice.sends[0].Subject != "Hello" {
		t.Fatalf("%d sends: %+v", n, e.alice.sends)
	}
	if r, b := e.do(t, "POST", "/api/accounts/alice/send", sendBody(id, "bob"), nil); r.StatusCode != 202 || !strings.Contains(b, job.RecordKey) {
		t.Fatalf("repeat: %d %s", r.StatusCode, b)
	}
	changed := strings.Replace(sendBody(id, "bob"), `"Hi"`, `"Changed"`, 1)
	if r, _ := e.do(t, "POST", "/api/accounts/alice/send", changed, nil); r.StatusCode != 409 {
		t.Fatalf("conflict: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/accounts/bob/sends/"+id, "", nil); r.StatusCode != 404 {
		t.Fatalf("other account: %d", r.StatusCode)
	}
	for name, body := range map[string]string{
		"self":           sendBody("6d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", "alice"),
		"unknown":        sendBody("6d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", "zed"),
		"bad id":         sendBody("not-a-uuid", "bob"),
		"uppercase id":   sendBody(strings.ToUpper(id), "bob"),
		"no recipients":  sendBody(id),
		"too many":       sendBody(id, "bob", "alice", "zed"),
		"duplicate":      sendBody(id, "bob", "bob"),
		"blank text":     `{"id":"` + id + `","to":["bob"],"subject":"","text":"  "}`,
		"long subject":   `{"id":"` + id + `","to":["bob"],"subject":"` + strings.Repeat("s", 201) + `","text":"x"}`,
		"bad replyTo":    `{"id":"` + id + `","to":["bob"],"subject":"","text":"x","replyTo":"nope"}`,
		"not an object":  `[]`,
		"subject number": `{"id":"` + id + `","to":["bob"],"subject":1,"text":"x"}`,
	} {
		if r, _ := e.do(t, "POST", "/api/accounts/alice/send", body, nil); r.StatusCode != 400 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
}

func TestSendFailureAndResume(t *testing.T) {
	e := setup(t, true)
	e.alice.failNext = true
	id := "7d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f"
	e.do(t, "POST", "/api/accounts/alice/send", sendBody(id, "bob"), nil)
	job := e.finish(t, "alice", id)
	if job.State != "failed" || job.Error != msgPaused {
		t.Fatalf("job %+v", job)
	}
	req, err := e.db.Request(context.Background(), "alice", id)
	if err != nil || req.Checkpoint == nil {
		t.Fatalf("stored checkpoint: %+v, %v", req, err)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sends/"+id+"/resume", "{}", nil); r.StatusCode != 202 {
		t.Fatalf("resume: %d", r.StatusCode)
	}
	job = e.finish(t, "alice", id)
	if job.State != "sent" || e.alice.resumes != 1 || len(e.alice.sends) != 1 {
		t.Fatalf("after resume %+v, %d resumes, %d sends", job, e.alice.resumes, len(e.alice.sends))
	}
	// Resuming a sent job does nothing.
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sends/"+id+"/resume", "{}", nil); r.StatusCode != 202 || e.alice.resumes != 1 {
		t.Fatalf("resume sent: %d, %d", r.StatusCode, e.alice.resumes)
	}
	if r, _ := e.do(t, "POST", "/api/accounts/alice/sends/8d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f/resume", "{}", nil); r.StatusCode != 404 {
		t.Fatalf("resume unknown: %d", r.StatusCode)
	}
}

func envelope(sender, subject, text string, ancestors []any) map[string]any {
	c := map[string]any{"sender": sender, "to": []any{"did:web:bob.test"}, "cc": []any{}, "subject": subject,
		"createdAt": "2026-11-28T18:00:00.000Z", "body": map[string]any{"$type": "network.atmail.markdown", "text": text}}
	if ancestors != nil {
		c["ancestors"] = ancestors
	}
	return map[string]any{"$type": "network.atmail.envelope", "contents": c}
}

func TestReplyAndListing(t *testing.T) {
	e := setup(t, true)
	parentKey := strings.Repeat("c", 64)
	e.bob.byKey = map[string]*atmail.PairSnapshot{}
	reply := map[string]any{"id": "9d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", "to": []string{"alice"}, "subject": "", "text": "x", "replyTo": parentKey}
	b, _ := json.Marshal(reply)
	if r, _ := e.do(t, "POST", "/api/accounts/bob/send", string(b), nil); r.StatusCode != 404 {
		t.Fatalf("reply to missing: %d", r.StatusCode)
	}
	e.bob.byKey[parentKey] = &atmail.PairSnapshot{}
	if r, _ := e.do(t, "POST", "/api/accounts/bob/send", string(b), nil); r.StatusCode != 202 {
		t.Fatalf("reply: %d", r.StatusCode)
	}
	if job := e.finish(t, "bob", "9d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f"); job.State != "sent" || len(e.bob.replies) != 1 || e.bob.replies[0] != parentKey {
		t.Fatalf("reply job %+v, replies %v", job, e.bob.replies)
	}

	// A listed message with one missing ancestor.
	missing := map[string]any{"sender": "did:web:carol.test", "messageId": "e44c7a2c-6395-4556-bbc6-a93ceb6eb35d"}
	e.alice.pairs = []atmail.PairSnapshot{{
		Mail:  atmail.Snapshot{RecordKey: strings.Repeat("d", 64), Value: map[string]any{"envelope": envelope("did:web:bob.test", "Re: x", "<b>hi</b>", []any{missing})}},
		State: atmail.Snapshot{Value: map[string]any{"placement": "inbox"}},
	}}
	r, body := e.do(t, "GET", "/api/accounts/alice/mail?view=inbox", "", nil)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil || r.StatusCode != 200 || len(page.Items) != 1 {
		t.Fatalf("list %d %s", r.StatusCode, body)
	}
	it := page.Items[0]
	sender, _ := it["sender"].(map[string]any)
	history, _ := it["history"].([]any)
	if it["text"] != "<b>hi</b>" || it["placement"] != "inbox" || sender["id"] != "bob" || len(history) != 1 {
		t.Fatalf("item %v", it)
	}
	h, _ := history[0].(map[string]any)
	hs, _ := h["sender"].(map[string]any)
	if h["source"] != "missing" || hs["id"] != "" || hs["name"] != "did:web:carol.test" {
		t.Fatalf("history %v", h)
	}
}

func TestSyncSharesAPass(t *testing.T) {
	e := setup(t, true)
	e.alice.syncGate = make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, b := e.do(t, "POST", "/api/accounts/alice/sync", "{}", nil); r.StatusCode != 200 || !strings.Contains(b, "syncedAt") {
				t.Errorf("sync: %d %s", r.StatusCode, b)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(e.alice.syncGate)
	wg.Wait()
	if n := e.alice.syncs.Load(); n != 1 {
		t.Fatalf("%d passes for 3 concurrent requests", n)
	}
}

func TestValidateSendLengthsUseUTF16(t *testing.T) {
	// 100 emoji are 200 UTF-16 units: at the subject limit, not over it.
	id := "5d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f"
	b, _ := json.Marshal(map[string]any{"id": id, "to": []string{"bob"}, "subject": strings.Repeat("😀", 100), "text": "x"})
	if _, err := validateSend(b); err != nil {
		t.Fatalf("200 units: %v", err)
	}
	b, _ = json.Marshal(map[string]any{"id": id, "to": []string{"bob"}, "subject": strings.Repeat("😀", 100) + "x", "text": "x"})
	if _, err := validateSend(b); err == nil {
		t.Fatal("accepted 201 units")
	}
}
