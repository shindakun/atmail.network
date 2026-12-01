package atmail

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Session is an authenticated connection to the account's own PDS.
type Session interface {
	// DID is the account.
	DID() syntax.DID
	// Do sends req to the account's PDS with authentication. req.URL holds
	// only the path and query, which always start with /xrpc/.
	Do(req *http.Request) (*http.Response, error)
}

// NetworkConfig sets up requests to other hosts.
type NetworkConfig struct {
	// AllowPrivate permits private network addresses. Only test networks
	// need it.
	AllowPrivate bool
	// RootCAs replaces the system roots when set.
	RootCAs *x509.CertPool
	// PLCURL is the PLC directory; empty means the default.
	PLCURL string
	// UserAgent is sent on requests to other hosts when set.
	UserAgent string
}

// Config sets up a Client.
type Config struct {
	Session Session
	// Mailbox and Store are the account's spaces. Both belong to its DID.
	Mailbox syntax.SpaceRef
	Store   syntax.SpaceRef
	Network NetworkConfig
	// Checkpoints persists sends; nil keeps them only in SendError.
	Checkpoints CheckpointStore
	// Limits are the receiver limits this account advertises; nil means the
	// protocol ceilings.
	Limits map[string]any
	// Progress and Mirrors persist sync state; nil keeps it in memory.
	Progress MailboxProgressStore
	Mirrors  MirrorStore
	// Admission screens and limits mailbox writers before sync fetches them.
	Admission Admission
	// MaxBlobFetches bounds concurrent blob fetches; zero means 4.
	MaxBlobFetches int
	// Now replaces time.Now, for tests.
	Now func() time.Time
}

// Client sends and imports mail for one account.
type Client struct {
	cfg     Config
	store   Store
	ad      adapter
	syncing sync.Mutex
	fetches chan struct{}
}

// New returns a Client that talks to Spaces.
func New(cfg Config) (*Client, error) {
	if cfg.Session == nil {
		return nil, errors.New("atmail: Config.Session is required")
	}
	ad, err := newSpacesAdapter(cfg)
	if err != nil {
		return nil, err
	}
	return newClient(cfg, ad)
}

func newClient(cfg Config, ad adapter) (*Client, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Progress == nil || cfg.Mirrors == nil {
		mem := newMemoryProgress()
		if cfg.Progress == nil {
			cfg.Progress = mem
		}
		if cfg.Mirrors == nil {
			cfg.Mirrors = mem
		}
	}
	if cfg.MaxBlobFetches <= 0 {
		cfg.MaxBlobFetches = 4
	}
	did := cfg.Session.DID()
	store := Store{OwnerDID: did, Space: cfg.Store}
	if err := store.check(); err != nil {
		return nil, err
	}
	if err := requireMailbox(cfg.Mailbox, did); err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, store: store, ad: ad, fetches: make(chan struct{}, cfg.MaxBlobFetches)}, nil
}

// resolve turns each handle among the recipients into a pinned DID.
func (c *Client) resolve(ctx context.Context, in ComposeInput) (ComposeInput, error) {
	out := in
	cache := map[string]string{}
	conv := func(list []string) ([]string, error) {
		var res []string
		for _, a := range list {
			if did, ok := cache[a]; ok {
				res = append(res, did)
				continue
			}
			did := a
			if _, err := syntax.ParseDID(a); err != nil {
				d, err := c.ad.resolveHandle(ctx, a)
				if err != nil {
					return nil, err
				}
				did = d.String()
			}
			if _, err := syntax.ParseDID(did); err != nil {
				return nil, &Error{Code: CodeInvalidDid}
			}
			cache[a] = did
			res = append(res, did)
		}
		return res, nil
	}
	var err error
	if out.To, err = conv(in.To); err != nil {
		return out, err
	}
	if out.Cc, err = conv(in.Cc); err != nil {
		return out, err
	}
	out.Bcc, err = conv(in.Bcc)
	return out, err
}

// SendOptions set how a send forwards thread context.
type SendOptions struct {
	// OmitContext sends no ancestor envelopes.
	OmitContext bool
	// Context, when set, selects the ancestor envelopes each recipient
	// receives. Nil includes every available ancestor. Returning false
	// withholds an envelope, never a reference.
	Context func(r Recipient, envelope map[string]any) bool
	// Checkpoints persists this send's checkpoint, in place of
	// Config.Checkpoints.
	Checkpoints CheckpointStore
}

// Send sends a new message. Recipients may be DIDs or handles. On SendError,
// call ResumeSend with its checkpoint; never call Send again for the same
// message.
func (c *Client) Send(ctx context.Context, input ComposeInput, opts SendOptions) (*SentMessage, error) {
	resolved, err := c.resolve(ctx, input)
	if err != nil {
		return nil, err
	}
	now := c.cfg.Now()
	d, err := createDraft(resolved, newUUID(), now)
	if err != nil {
		return nil, err
	}
	m, err := finalizeDraft(d, c.store.OwnerDID, newUUID(), now)
	if err != nil {
		return nil, err
	}
	var targets []Recipient
	for _, r := range m.Recipients {
		t, err := c.ad.discover(ctx, r.DID)
		if err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	contexts, err := c.contexts(ctx, m, targets, opts)
	if err != nil {
		return nil, err
	}
	p, err := prepareSend(m, targets, now, contexts)
	if err != nil {
		return nil, err
	}
	// Context attachments come from the sender's own retained copies.
	ctxBlobs, err := readAttachments(mailAttachments(map[string]any{}, sentContext(p)), func(b atdata.Blob) ([]byte, error) {
		return c.readBlob(ctx, b, c.store.Space, c.store.OwnerDID)
	})
	if err != nil {
		return nil, err
	}
	blobs := append(append([]AttachmentData{}, d.blobs...), ctxBlobs...)
	return c.ResumeSend(ctx, &SendCheckpoint{Version: 1, Store: c.store.Space, Prepared: *p, Blobs: blobs}, opts)
}

// contexts selects each recipient's ancestor envelopes from the retained
// parents and the context they carry, as sendPreparedDraft does.
func (c *Client) contexts(ctx context.Context, m *FinalizedMessage, targets []Recipient, opts SendOptions) (map[syntax.DID][]any, error) {
	refs := arr(obj(m.Envelope["contents"])["ancestors"])
	if opts.OmitContext || len(refs) == 0 {
		return nil, nil
	}
	supplied := map[syntax.CID]map[string]any{}
	for _, r := range refs {
		ref := refOf(r)
		key, err := mailKey(ref.Sender, ref.MessageID)
		if err != nil {
			return nil, err
		}
		item, err := c.GetMail(ctx, key)
		if err != nil {
			return nil, err
		}
		if item == nil {
			continue
		}
		for _, e := range append([]any{item.Mail.Value["envelope"]}, arr(item.Mail.Value["context"])...) {
			env := obj(e)
			cid, err := cidOf(env)
			if err != nil {
				return nil, err
			}
			supplied[cid] = env
		}
	}
	var available []map[string]any
	for _, r := range refs {
		if env, ok := supplied[refOf(r).EnvelopeCID]; ok {
			available = append(available, env)
		}
	}
	out := map[syntax.DID][]any{}
	for _, t := range targets {
		for _, env := range available {
			if opts.Context == nil || opts.Context(t, env) {
				out[t.DID] = append(out[t.DID], env)
			}
		}
	}
	return out, nil
}

// Reply sends a reply to stored mail. Recipients are explicit, so a reply
// never reveals Bcc or widens the audience by itself. An empty subject
// becomes "Re: " and the parent's subject.
func (c *Client) Reply(ctx context.Context, recordKey string, input ComposeInput, opts SendOptions) (*SentMessage, error) {
	parent, err := c.GetMail(ctx, recordKey)
	if err != nil {
		return nil, err
	}
	if parent == nil {
		return nil, &Error{Code: CodeMailNotFound}
	}
	env := parent.Mail.Value["envelope"]
	subject := str(obj(obj(env)["contents"])["subject"])
	if input.Subject == "" {
		input.Subject = subject
		if !strings.HasPrefix(strings.ToLower(subject), "re:") {
			input.Subject = "Re: " + subject
		}
	}
	input.Ancestors = replyAncestors(obj(env), syntax.CID(linkString(parent.Mail.Value["envelopeCid"])))
	return c.Send(ctx, input, opts)
}

// replyAncestors appends the parent to its ancestors, keeping the root and
// the most recent entries within 32 (spec §5.1).
func replyAncestors(env map[string]any, envCID syntax.CID) []MessageRef {
	var refs []MessageRef
	for _, a := range arr(obj(env["contents"])["ancestors"]) {
		refs = append(refs, refOf(a))
	}
	c := obj(env["contents"])
	refs = append(refs, MessageRef{Sender: syntax.DID(str(c["sender"])), MessageID: str(c["messageId"]), EnvelopeCID: envCID})
	if len(refs) > 32 {
		refs = append([]MessageRef{refs[0]}, refs[len(refs)-31:]...)
	}
	return refs
}

// ResumeSend continues a send from its checkpoint. It never publishes a
// delivery twice and never recreates an uncertain copy. Only
// opts.Checkpoints applies.
func (c *Client) ResumeSend(ctx context.Context, cp *SendCheckpoint, opts SendOptions) (*SentMessage, error) {
	store := c.cfg.Checkpoints
	if opts.Checkpoints != nil {
		store = opts.Checkpoints
	}
	return runSend(ctx, c.ad, c.store, cp, store, c.cfg.Now)
}

// ReceiveStatus is the outcome of Receive.
type ReceiveStatus string

// The outcomes.
const (
	Received       ReceiveStatus = "received"
	Duplicate      ReceiveStatus = "duplicate"
	AlreadyDeleted ReceiveStatus = "alreadyDeleted"
)

// ReceiveOptions set the initial state of imported mail.
type ReceiveOptions struct {
	Read   bool
	Labels []string
}

// ReceiveResult is the outcome of Receive and the retained pair, when there
// is one.
type ReceiveResult struct {
	Status ReceiveStatus
	Pair   *MailPair
}

// Receive imports one known delivery from the account's mailbox.
func (c *Client) Receive(ctx context.Context, uri string, opts ReceiveOptions) (*ReceiveResult, error) {
	src, err := c.ad.getDelivery(ctx, uri)
	if err != nil {
		return nil, err
	}
	if err := rule(src.URI == uri, CodeDeliveryURIMismatch); err != nil {
		return nil, err
	}
	candidate, err := inspectDelivery(src, importOptions{
		owner: c.store.OwnerDID, mailbox: c.cfg.Mailbox, limits: c.cfg.Limits,
		receivedAt: c.cfg.Now(), read: opts.Read, labels: opts.Labels,
	})
	if err != nil {
		return nil, err
	}
	return c.retain(ctx, candidate)
}

// readBlob reads one blob under the fetch semaphore (docs/0007 S8).
func (c *Client) readBlob(ctx context.Context, b atdata.Blob, space syntax.SpaceRef, writer syntax.DID) ([]byte, error) {
	select {
	case c.fetches <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.fetches }()
	return c.ad.readBlob(ctx, b, space, writer, b.Size)
}

// retain stores an inspected delivery, as retainMail does.
func (c *Client) retain(ctx context.Context, candidate *MailPair) (*ReceiveResult, error) {
	snap, err := c.ad.getMail(ctx, c.store, candidate.RecordKey)
	if err != nil {
		return nil, err
	}
	retention, err := planRetention(c.store, candidate, snap, copyNeverAttempted)
	if err != nil {
		return nil, err
	}
	if retention.suppressed {
		return &ReceiveResult{Status: AlreadyDeleted}, nil
	}
	if len(retention.plan.writes) == 0 && snap.Kind == MailPresent {
		return &ReceiveResult{Status: Duplicate, Pair: &MailPair{RecordKey: candidate.RecordKey, Mail: snap.Pair.Mail.Value, State: snap.Pair.State.Value}}, nil
	}
	writer := syntax.DID(str(obj(obj(candidate.Mail["envelope"])["contents"])["sender"]))
	blobs, err := readAttachments(mailAttachments(obj(candidate.Mail["envelope"]), arr(candidate.Mail["context"])), func(b atdata.Blob) ([]byte, error) {
		return c.readBlob(ctx, b, c.cfg.Mailbox, writer)
	})
	if err != nil {
		return nil, err
	}
	if err := c.ad.commit(ctx, retention.plan, blobs); err != nil {
		return nil, err
	}
	pair := candidate
	if snap.Kind == MailPresent {
		pair = &MailPair{RecordKey: candidate.RecordKey, Mail: snap.Pair.Mail.Value, State: snap.Pair.State.Value}
	}
	for _, w := range retention.plan.writes {
		switch w.value["$type"] {
		case collMail:
			pair.Mail = w.value
		case collState:
			pair.State = w.value
		}
	}
	return &ReceiveResult{Status: Received, Pair: pair}, nil
}
