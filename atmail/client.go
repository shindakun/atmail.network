package atmail

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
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
	// Now replaces time.Now, for tests.
	Now func() time.Time
}

// Client sends and imports mail for one account.
type Client struct {
	cfg   Config
	store Store
	ad    adapter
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
	did := cfg.Session.DID()
	store := Store{OwnerDID: did, Space: cfg.Store}
	if err := store.check(); err != nil {
		return nil, err
	}
	if err := requireMailbox(cfg.Mailbox, did); err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, store: store, ad: ad}, nil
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

// Send sends a new message. Recipients may be DIDs or handles. On SendError,
// call ResumeSend with its checkpoint; never call Send again for the same
// message.
func (c *Client) Send(ctx context.Context, input ComposeInput) (*SentMessage, error) {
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
	p, err := prepareSend(m, targets, now)
	if err != nil {
		return nil, err
	}
	return c.ResumeSend(ctx, &SendCheckpoint{Version: 1, Store: c.store.Space, Prepared: *p, Blobs: d.blobs})
}

// ResumeSend continues a send from its checkpoint. It never publishes a
// delivery twice and never recreates an uncertain copy.
func (c *Client) ResumeSend(ctx context.Context, cp *SendCheckpoint) (*SentMessage, error) {
	return runSend(ctx, c.ad, c.store, cp, c.cfg.Checkpoints, c.cfg.Now)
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
		return c.ad.readBlob(ctx, b, c.cfg.Mailbox, writer, b.Size)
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
