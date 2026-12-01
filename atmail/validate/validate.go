// Package validate applies the Atmail version 1 rules (spec §3–§5) on top of
// Lexicon validation.
//
// Rules run in the same order as conformance/lib/protocol.mjs, so the first
// failing rule, and with it the diagnostic code, matches the Node runner.
package validate

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/lexicon"
)

// Code is a fixture diagnostic. Codes are not RPC error names.
type Code string

// Diagnostic codes, as named in conformance/lib/protocol.mjs.
const (
	AttachmentCoverage             Code = "AttachmentCoverage"
	AttachmentIndex                Code = "AttachmentIndex"
	AttachmentTooLarge             Code = "AttachmentTooLarge"
	AttachmentsTooLarge            Code = "AttachmentsTooLarge"
	BccLeak                        Code = "BccLeak"
	BlankLabelName                 Code = "BlankLabelName"
	BlobCidMismatch                Code = "BlobCidMismatch"
	BlobSizeMismatch               Code = "BlobSizeMismatch"
	ContextNotAncestor             Code = "ContextNotAncestor"
	ContextOrder                   Code = "ContextOrder"
	DeliveryTooLarge               Code = "DeliveryTooLarge"
	DuplicateAncestor              Code = "DuplicateAncestor"
	DuplicateAttachmentIndex       Code = "DuplicateAttachmentIndex"
	DuplicateLabel                 Code = "DuplicateLabel"
	DuplicateRecipient             Code = "DuplicateRecipient"
	DuplicateVersion               Code = "DuplicateVersion"
	EmbeddedAttachmentBlob         Code = "EmbeddedAttachmentBlob"
	EnvelopeCidMismatch            Code = "EnvelopeCidMismatch"
	FinalizedDraftContents         Code = "FinalizedDraftContents"
	InvalidBodyType                Code = "InvalidBodyType"
	InvalidEnvelopeCid             Code = "InvalidEnvelopeCid"
	InvalidLabel                   Code = "InvalidLabel"
	InvalidLabelColor              Code = "InvalidLabelColor"
	InvalidMailKey                 Code = "InvalidMailKey"
	InvalidMailboxType             Code = "InvalidMailboxType"
	InvalidScreenPlacement         Code = "InvalidScreenPlacement"
	InvalidUUID                    Code = "InvalidUuid"
	MailKeyMismatch                Code = "MailKeyMismatch"
	MailboxAuthorityMismatch       Code = "MailboxAuthorityMismatch"
	MissingBodyType                Code = "MissingBodyType"
	MissingSentAt                  Code = "MissingSentAt"
	MissingVisibleRecipient        Code = "MissingVisibleRecipient"
	NestedContext                  Code = "NestedContext"
	PrivateRecipientsOwnerMismatch Code = "PrivateRecipientsOwnerMismatch"
	PrivateStoreAdvertisement      Code = "PrivateStoreAdvertisement"
	ProvenanceMismatch             Code = "ProvenanceMismatch"
	RecipientRoleMismatch          Code = "RecipientRoleMismatch"
	RecordTooLarge                 Code = "RecordTooLarge"
	SelfAncestor                   Code = "SelfAncestor"
	SenderMismatch                 Code = "SenderMismatch"
	TooManyAttachments             Code = "TooManyAttachments"
	TooManyRecipients              Code = "TooManyRecipients"
	TooManyVisibleRecipients       Code = "TooManyVisibleRecipients"
	UnsupportedDraftBody           Code = "UnsupportedDraftBody"
	UnsupportedEnvelope            Code = "UnsupportedEnvelope"
	UnsupportedVersion             Code = "UnsupportedVersion"
)

// Error is an Atmail rule violation.
type Error struct {
	Code Code
}

func (e *Error) Error() string { return string(e.Code) }

// CodeOf returns the diagnostic code of err, or "" when err is not an *Error.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Context is the trusted context of a value. Empty fields skip the checks that
// need them.
type Context struct {
	RecordKey string
	OwnerDID  string
	AuthorDID string
	Space     string
	Limits    map[string]any
	Envelope  map[string]any
}

var (
	uuidPattern    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	mailKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	colorPattern   = regexp.MustCompile(`^#[0-9a-f]{6}$`)
	fixedLabels    = map[string]bool{"archive": true, "trash": true, "screen": true}
	privateCaps    = map[string]int64{"mail": 1048576, "state": 131072, "draft": 1048576, "label": 4096}
)

// failure carries a rule violation out of nested checks.
type failure struct{ code Code }

func require(ok bool, code Code) {
	if !ok {
		panic(failure{code})
	}
}

// Value runs Lexicon validation, then the Atmail rules for the value's $type.
func Value(value map[string]any, ctx Context) (err error) {
	cat, err := lexicon.Load()
	if err != nil {
		return err
	}
	if err := cat.Validate(value, ctx.RecordKey); err != nil {
		return fmt.Errorf("lexicon: %w", err)
	}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(failure)
			if !ok {
				panic(r)
			}
			err = &Error{Code: f.code}
		}
	}()
	atmail(value, ctx)
	return nil
}

func atmail(value map[string]any, ctx Context) {
	kind := strings.TrimPrefix(str(value["$type"]), "network.atmail.")
	if limit, ok := privateCaps[kind]; ok {
		require(size(value) <= limit, RecordTooLarge)
	}
	if kind == "draft" || kind == "label" {
		uuid(ctx.RecordKey)
	}
	if kind == "mail" || kind == "state" {
		require(mailKeyPattern.MatchString(ctx.RecordKey), InvalidMailKey)
	}
	switch kind {
	case "declaration":
		unique(arr(value["versions"]), DuplicateVersion)
		mailboxFor(str(value["mailbox"]), ctx.OwnerDID)
		_, hasStore := value["store"]
		require(!hasStore, PrivateStoreAdvertisement)
	case "envelope":
		envelopeRules(value, Ceilings)
	case "markdown":
		bodyRules(value, false)
	case "envelope#contents":
		contentsRules(value, false)
	case "draft#contents":
		contentsRules(value, true)
	case "delivery":
		require(num(value["version"]) == 1, UnsupportedVersion)
		limits := EffectiveLimits(ctx.Limits)
		require(size(value) <= limits.MaxDeliveryBytes, DeliveryTooLarge)
		if ctx.Space != "" {
			mailboxFor(ctx.Space, "")
		}
		env := obj(value["envelope"])
		envelopeRules(env, limits)
		contextRules(env, arr(value["context"]), limits)
		if ctx.AuthorDID != "" {
			require(str(obj(env["contents"])["sender"]) == ctx.AuthorDID, SenderMismatch)
		}
		verifyEnvelope(value)
	case "mail":
		mailRules(value, ctx)
	case "state":
		stateRules(value, ctx)
	case "label":
		name := strings.TrimFunc(str(value["name"]), isJSWhitespace)
		require(name != "", BlankLabelName)
		if c, ok := value["color"]; ok {
			require(colorPattern.MatchString(str(c)), InvalidLabelColor)
		}
	case "draft":
		contents := obj(value["contents"])
		contentsRules(contents, true)
		attachmentRules(contents, arr(value["attachments"]), Ceilings)
		distinct := map[string]bool{}
		for _, list := range [][]any{arr(contents["to"]), arr(contents["cc"]), arr(value["bcc"])} {
			for _, d := range list {
				distinct[str(d)] = true
			}
		}
		require(len(distinct) <= 100, TooManyRecipients)
	}
}

func mailRules(value map[string]any, ctx Context) {
	env := obj(value["envelope"])
	envelopeRules(env, Ceilings)
	contextRules(env, arr(value["context"]), Ceilings)
	verifyEnvelope(value)
	contents := obj(env["contents"])
	sender := str(contents["sender"])
	if recipients, ok := value["recipients"]; ok {
		if ctx.OwnerDID != "" {
			require(sender == ctx.OwnerDID, PrivateRecipientsOwnerMismatch)
		}
		var dids []any
		roles := map[string]string{}
		for _, r := range arr(recipients) {
			did := str(obj(r)["did"])
			dids = append(dids, did)
			roles[did] = str(obj(r)["role"])
		}
		unique(dids, DuplicateRecipient)
		to, cc := strs(contents["to"]), strs(contents["cc"])
		for _, did := range append(append([]string{}, to...), cc...) {
			_, ok := roles[did]
			require(ok, MissingVisibleRecipient)
		}
		for _, r := range arr(recipients) {
			did := str(obj(r)["did"])
			role := "bcc"
			if contains(to, did) {
				role = "to"
			} else if contains(cc, did) {
				role = "cc"
			}
			require(str(obj(r)["role"]) == role, RecipientRoleMismatch)
		}
	}
	require(ctx.RecordKey == mailKey(sender, str(contents["messageId"])), MailKeyMismatch)
	if received, ok := value["received"]; ok {
		rec := obj(received)
		require(str(rec["sender"]) == sender, SenderMismatch)
		u := str(rec["deliveryUri"])
		require(lexicon.IsSpaceRecordURI(u), ProvenanceMismatch)
		uri, _ := syntax.ParseSpaceURI(u)
		require(uri.Repo().String() == str(rec["sender"]) && uri.Collection().String() == "network.atmail.delivery", ProvenanceMismatch)
		mailboxFor(uri.SpaceRef().String(), ctx.OwnerDID)
		cborCID(rec["deliveryCid"])
	}
}

func stateRules(value map[string]any, ctx Context) {
	placement := str(value["placement"])
	if placement == "outbox" {
		_, ok := value["sentAt"]
		require(ok, MissingSentAt)
	}
	labels := arr(value["labels"])
	for _, l := range labels {
		require(fixedLabels[str(l)] || uuidPattern.MatchString(str(l)), InvalidLabel)
	}
	unique(labels, DuplicateLabel)
	require(!contains(strs(labels), "screen") || placement == "inbox", InvalidScreenPlacement)
	if ctx.Envelope != nil {
		c := obj(ctx.Envelope["contents"])
		require(ctx.RecordKey == mailKey(str(c["sender"]), str(c["messageId"])), MailKeyMismatch)
	}
}

func bodyRules(body map[string]any, draft bool) {
	t, ok := body["$type"].(string)
	require(body != nil && ok, MissingBodyType)
	parts := strings.Split(t, "#")
	_, nsidErr := syntax.ParseNSID(parts[0])
	require(nsidErr == nil && len(parts) <= 2 && (len(parts) == 1 || parts[1] != "main"), InvalidBodyType)
	if draft && t != "network.atmail.markdown" {
		panic(failure{UnsupportedDraftBody})
	}
	_, hasBcc := body["bcc"]
	require(!hasBcc, BccLeak)
	require(!hasBlob(body), EmbeddedAttachmentBlob)
}

func contentsRules(contents map[string]any, draft bool) {
	if draft {
		for _, k := range []string{"sender", "messageId", "createdAt"} {
			_, ok := contents[k]
			require(!ok, FinalizedDraftContents)
		}
	} else {
		uuid(str(contents["messageId"]))
	}
	_, hasBcc := contents["bcc"]
	require(!hasBcc, BccLeak)
	require(!hasBlob(contents), EmbeddedAttachmentBlob)
	to, cc := arr(contents["to"]), arr(contents["cc"])
	unique(append(append([]any{}, to...), cc...), DuplicateRecipient)
	require(len(to)+len(cc) <= 100, TooManyVisibleRecipients)
	ancestors := arr(contents["ancestors"])
	var ids []any
	for _, a := range ancestors {
		ref := obj(a)
		ids = append(ids, str(ref["sender"])+"\x00"+str(ref["messageId"]))
	}
	unique(ids, DuplicateAncestor)
	for _, a := range ancestors {
		ref := obj(a)
		self := str(ref["sender"]) == str(contents["sender"]) && str(ref["messageId"]) == str(contents["messageId"])
		require(draft || !self, SelfAncestor)
		uuid(str(ref["messageId"]))
		cborCID(ref["envelopeCid"])
	}
	bodyRules(obj(contents["body"]), draft)
}

func attachmentRules(contents map[string]any, attachments []any, limits Limits) {
	checkAttachmentTotals(attachments, limits)
	files := arr(contents["files"])
	require(len(files) == len(attachments), AttachmentCoverage)
	var indices []any
	for _, f := range files {
		i := num(obj(f)["attachment"])
		require(i >= 0 && i < int64(len(attachments)), AttachmentIndex)
		indices = append(indices, i)
	}
	unique(indices, DuplicateAttachmentIndex)
}

func checkAttachmentTotals(attachments []any, limits Limits) {
	require(int64(len(attachments)) <= limits.MaxAttachments, TooManyAttachments)
	var total int64
	for _, a := range attachments {
		require(blobSize(a) <= limits.MaxAttachmentBytes, AttachmentTooLarge)
	}
	for _, a := range attachments {
		total += blobSize(a)
	}
	require(total <= limits.MaxTotalAttachmentBytes, AttachmentsTooLarge)
}

func envelopeRules(env map[string]any, limits Limits) {
	if str(env["$type"]) != "network.atmail.envelope" {
		panic(failure{UnsupportedEnvelope})
	}
	_, hasBcc := env["bcc"]
	require(!hasBcc, BccLeak)
	contents := obj(env["contents"])
	_, nested := env["context"]
	_, nestedContents := contents["context"]
	require(!nested && !nestedContents, NestedContext)
	contentsRules(contents, false)
	outside := map[string]any{}
	for k, v := range env {
		if k != "attachments" {
			outside[k] = v
		}
	}
	require(!hasBlob(outside), EmbeddedAttachmentBlob)
	attachmentRules(contents, arr(env["attachments"]), limits)
}

func contextRules(env map[string]any, context []any, limits Limits) {
	ancestors := arr(obj(env["contents"])["ancestors"])
	previous := -1
	attachments := append([]any{}, arr(env["attachments"])...)
	for _, item := range context {
		e := obj(item)
		envelopeRules(e, Ceilings)
		cid := envelopeCID(e)
		c := obj(e["contents"])
		index := -1
		for i, a := range ancestors {
			ref := obj(a)
			if linkString(ref["envelopeCid"]) == cid && str(ref["sender"]) == str(c["sender"]) && str(ref["messageId"]) == str(c["messageId"]) {
				index = i
				break
			}
		}
		require(index >= 0, ContextNotAncestor)
		require(index > previous, ContextOrder)
		previous = index
		attachments = append(attachments, arr(e["attachments"])...)
	}
	checkAttachmentTotals(attachments, limits)
}

func verifyEnvelope(value map[string]any) {
	require(linkString(value["envelopeCid"]) == envelopeCID(obj(value["envelope"])), EnvelopeCidMismatch)
}

func mailboxFor(ref, did string) {
	r, err := syntax.ParseSpaceRef(ref)
	require(err == nil && r.SpaceType().String() == "network.atmail.mailbox", InvalidMailboxType)
	if did != "" {
		require(r.SpaceAuthority().String() == did, MailboxAuthorityMismatch)
	}
}

// cborCID requires a CIDv1 with the dag-cbor codec and a SHA-256 hash.
func cborCID(v any) {
	link, ok := v.(atdata.CIDLink)
	c := cid.Cid(link)
	require(ok && c.Defined() && c.Version() == 1 && c.Type() == cid.DagCBOR && c.Prefix().MhType == multihash.SHA2_256, InvalidEnvelopeCid)
}

func uuid(s string) { require(uuidPattern.MatchString(s), InvalidUUID) }

func unique(items []any, code Code) {
	seen := map[string]bool{}
	for _, it := range items {
		k := fmt.Sprint(it)
		require(!seen[k], code)
		seen[k] = true
	}
}

// hasBlob reports whether v contains a blob anywhere.
func hasBlob(v any) bool {
	switch t := v.(type) {
	case *atdata.Blob, atdata.Blob:
		return true
	case map[string]any:
		for _, c := range t {
			if hasBlob(c) {
				return true
			}
		}
	case []any:
		for _, c := range t {
			if hasBlob(c) {
				return true
			}
		}
	}
	return false
}

func blobSize(v any) int64 {
	switch b := v.(type) {
	case *atdata.Blob:
		return b.Size
	case atdata.Blob:
		return b.Size
	}
	return 0
}

func envelopeCID(env map[string]any) string {
	c, err := encoding.RecordCID(env)
	require(err == nil, EnvelopeCidMismatch)
	return string(c)
}

func mailKey(sender, messageID string) string {
	k, err := encoding.MailKey(syntax.DID(sender), messageID)
	if err != nil {
		return ""
	}
	return k
}

func size(v map[string]any) int64 {
	n, err := encoding.EncodedSize(v)
	if err != nil {
		return 1 << 62
	}
	return int64(n)
}

func linkString(v any) string {
	if l, ok := v.(atdata.CIDLink); ok {
		return l.String()
	}
	return ""
}

// isJSWhitespace matches the characters String.prototype.trim removes.
func isJSWhitespace(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func arr(v any) []any          { a, _ := v.([]any); return a }
func str(v any) string         { s, _ := v.(string); return s }

func num(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return -1
}

func strs(v any) []string {
	var out []string
	for _, x := range arr(v) {
		out = append(out, str(x))
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
