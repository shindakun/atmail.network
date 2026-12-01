# Atmail protocol draft

Status: initial design draft. Updated: 2026-11-30.

Atmail is personal mail over AT Protocol and Spaces. Sender-owned deliveries live
in recipient mailbox spaces; private store spaces hold independently retained
copies. Delivery is best effort, without receipts.

This spec assumes the AT Protocol data model, Lexicons, identity resolution, and
Spaces authorization and synchronization. It defines Atmail's additional contracts.
Section numbers are stable references; remaining dependencies are in §13.

## 1 Scope

Version 1 covers DID-addressed personal mail with To/Cc/Bcc, Markdown and extensible
bodies, subjects, attachments, threads, private drafts, sent copies, organization,
blocking, and multiple clients.

Store changes require online access. Cached reading is allowed; offline editing
and edit replay are outside this profile (§10).

Groups (§11), SMTP, HTML mail, read receipts, recall, and E2EE are future profiles.
Version 1 must not advertise those capabilities or preclude their addition.

## 2 Foundations

Atmail uses [Spaces][spaces] and the `network.atmail` namespace (`atmail.network`).
It depends on future record-CID CAS in `applyWrites` (§10.2). Personal mail requires
no [Groups][groups] host.

| Name | Kind | Purpose |
| --- | --- | --- |
| `network.atmail.declaration` | Public record | Advertise mail support and the mailbox reference. |
| `network.atmail.mailbox` | Space type | Receive deliveries addressed to the account. |
| `network.atmail.store` | Space type | Hold private mail, drafts, and state. |
| `network.atmail.delivery` | Record | Offer one message to one recipient. |
| `network.atmail.mail` | Record | Retain a delivered or sent message. |
| `network.atmail.state` | Record | Track read status, labels, placement, private notes, and first publication time. |
| `network.atmail.label` | Record | Define a private label with a stable identity, editable name, and optional color. |
| `network.atmail.draft` | Record | Hold saved editable mail. |
| `network.atmail.envelope` | Embedded object | Wrap typed cleartext contents and their attachment blobs. |
| `network.atmail.envelope#contents` | Embedded object | Hold mail headers, an extensible body, and attachment descriptions. |
| `network.atmail.markdown` | Embedded object | Supply a Markdown body with a `text` field. |
| `network.atmail.draft#contents` | Embedded object | Hold unfinished mail headers, a body, and attachment descriptions. |
| `network.atmail.defs#messageRef` | Shared object definition | Reference a message independently of its transport location. |
| `network.atmail.adapter.retention` | Record | Record retention and deletion suppression for one stored message (§5.11). |
| `network.atmail.adapter.publicationAttempt` | Record | Record that a delivery publication was attempted (§5.11). |
| `network.atmail.adapter.publication` | Record | Record that a delivery publication was confirmed (§5.11). |

## 3 Identity and discovery

Addresses are DIDs. Resolve handle input before sending and pin the recipient
DID across retries.

### 3.1 Public declaration

Publish `network.atmail.declaration` at public record key `self`:

```text
at://{recipientDid}/network.atmail.declaration/self
```

`mailbox` is a full Atmail mailbox space reference whose authority is the recipient
DID. `versions` and optional `limits` are defined in §§3.3–3.4.

```json
{
  "$type": "network.atmail.declaration",
  "versions": [1],
  "mailbox": "at:space/did:example:bob/network.atmail.mailbox/4x7nq9",
  "limits": {
    "maxDeliveryBytes": 524288,
    "maxAttachments": 10,
    "maxAttachmentBytes": 26214400,
    "maxTotalAttachmentBytes": 26214400
  }
}
```

Do not publish the private store reference, contacts, filtering rules, or
correspondence metadata in this declaration.

### 3.2 Resolution and mailbox identity

Version 1 advertises one active mailbox per account. Use a fresh opaque key for
each new mailbox and preserve it across host migration. Replacing the mailbox
updates the declaration's reference.

Five minutes is the recommended declaration-cache lifetime. Refresh expired
results before initial publication, and routing after host changes or failures.
Treat lookup failures as retryable, not as absent declarations.

Removing the declaration stops new discovery but does not revoke cached mailbox
access. To disable reception, reject writes to the mailbox as well.

### 3.3 Version advertisement and selection

`versions` must be a nonempty array of distinct positive integers; version 1
receivers include `1`. Order is immaterial.

Choose the highest advertised Atmail version the sender implements. With no
overlap, report an unsupported destination and skip publication. Set
`delivery.version` before the first attempt and preserve it across retries,
including ambiguous outcomes. Silence must not trigger fallback or another delivery.

Adding a body type through the open union does not itself require a protocol
version change.

### 3.4 Advertised limits

The `limits` object and each field are optional and apply to all advertised
versions, bounded by the selected version's ceilings:

| Field | Measurement | Version 1 ceiling |
| --- | --- | --- |
| `maxDeliveryBytes` | Complete canonical DRISL-CBOR encoded delivery, including envelope and metadata but excluding blob bytes. | 524,288 bytes (512 KiB). |
| `maxAttachments` | Total attachment entries in the envelope and context. | 10. |
| `maxAttachmentBytes` | Raw byte length of each attachment. | 26,214,400 bytes (25 MiB). |
| `maxTotalAttachmentBytes` | Sum of raw attachment bytes across envelope and context positions, including repeated references to the same blob. | 26,214,400 bytes (25 MiB). |

Use the smaller of the advertised value and protocol ceiling; omission uses the
ceiling. Values are integers: byte limits are positive, and `maxAttachments` is
nonnegative, with zero disabling attachments. Other structural limits remain
fixed by §5.5.

Validate per recipient before publication. Report incompatibility locally without
truncating content or dropping attachments. Receivers apply current limits and
admission policy even when the declaration is cached.

## 4 Actors and storage

Receiving may run in a client, a background service, or multiple coordinated
importers. Background availability is optional; import consistency is not (§5.3).

Each account uses two spaces:

| Space | Purpose | Proposed policy |
| --- | --- | --- |
| Mailbox | Hold incoming deliveries addressed to this account. | `com.atproto.memberspace.policy` with `publicWrite: true`, `publicRead: false`, and no additional readers. |
| Store | Store received and sent copies, drafts, and mail state. | `com.atproto.personalspace.policy`. |

The types are `network.atmail.mailbox` and `network.atmail.store`. Senders write
deliveries in their own repositories within recipient mailbox spaces; recipients
write retained copies into their own stores.

Blocking may restrict mailbox writers but must not grant them read access.
Atmail uses its own mailbox type, not `org.atgrp.inbox`.

## 5 Data model

### 5.1 Message

A message is an immutable envelope shared by its deliveries.
`network.atmail.envelope` requires:

| Field | Meaning |
| --- | --- |
| `contents` | A `network.atmail.envelope#contents` object containing the mail headers, body, and attachment descriptions. |
| `attachments` | An ordered array of native AT Protocol blob references; empty when there are no attachments. |

`contents` directly references `network.atmail.envelope#contents`; `contents.body`
is an open union initially listing `network.atmail.markdown`.

Contents fields are required unless marked optional:

| Field | Meaning |
| --- | --- |
| `messageId` | String containing a lowercase UUIDv4, generated once per send and shared across recipients and retries. |
| `sender` | DID string, checked against authenticated delivery authorship. |
| `to` and `cc` | Ordered arrays of DID strings; either may be empty. No duplicate DID within or across these lists. |
| `subject` | Subject string; an empty subject is permitted. |
| `body` | Open union of body objects, initially listing `network.atmail.markdown`. Every body includes its `$type`. |
| `files` | Array of `network.atmail.defs#file` objects, empty when there are no attachments. Each entry has a nonnegative integer `attachment` index and a display `name` string. |
| `createdAt` | Datetime string supplied by the sender when finalizing the message; not a trusted delivery time. |
| `ancestors` | Optional array of `network.atmail.defs#messageRef` objects (`sender`, `messageId`, `envelopeCid`), oldest first. The final entry is the immediate parent; absent or empty starts a conversation. |

`network.atmail.markdown` defines required `text`, which may be empty. Version 1
clients must support it and compose it by default. Render
[CommonMark 0.31.2][commonmark] with the restrictions in §9. Headers, threading,
and file descriptions come from `contents`, never similarly named body fields.

File indices are zero-based, unique, in range, and cover every outer attachment.
Names belong in `contents.files`. Each attachment position counts toward limits,
even when CIDs repeat. Contents and bodies must not embed additional native blobs
or depend on remote attachment bytes for retained mail.

```json
{
  "$type": "network.atmail.envelope",
  "contents": {
    "messageId": "e44c7a2c-6395-4556-bbc6-a93ceb6eb35d",
    "sender": "did:example:alice",
    "to": [
      "did:example:bob"
    ],
    "cc": [],
    "subject": "Meeting notes",
    "body": {
      "$type": "network.atmail.markdown",
      "text": "Here are the **notes** from today."
    },
    "files": [
      {
        "attachment": 0,
        "name": "notes.txt"
      }
    ],
    "createdAt": "2026-11-28T18:00:00Z"
  },
  "attachments": [
    {
      "$type": "blob",
      "ref": {
        "$link": "bafkreibcgsmioidvboqp3q67cya5bannbghmf3avj7pfux5prjhev2bxdi"
      },
      "mimeType": "text/plain",
      "size": 20
    }
  ]
}
```

Unfamiliar bodies may be retained with the complete envelope and blobs. Validate
the contents headers and display them with an unsupported-body placeholder;
do not interpret an unfamiliar body as Markdown or claim to validate its profile.

`envelopeCid` is CIDv1, codec `0x71`, SHA-256 of the entire canonical DRISL-CBOR
envelope, including unknown fields and attachment order, excluding delivery and
store metadata. Preserve that exact value in retained copies.

Bcc stays in private composition, drafts, and sent copies. Bcc-only mail may have
empty To/Cc. Clients should warn that replying can reveal a Bcc recipient.

Corrections use new message IDs. A reply appends its parent's reference to the
parent's `ancestors`. Keep at most 32 entries, preserving the root and the most
recent ancestors, including the immediate parent. Ancestor identities must be
distinct and must not include the current message. Display mail even when some
ancestor envelopes are unavailable.

A delivery may supply exact ancestor envelopes in `context` (§5.2). References
establish ancestry; context supplies content. Context is outside the envelope and
its CID, so recipients can receive different context for the same message.

A future encrypted envelope uses a distinct Lexicon with ciphertext `contents`
and encrypted attachment blobs. The plaintext boundary is the entire contents
object, including headers and filenames.

### 5.2 Delivery record

`network.atmail.delivery` offers an envelope to the destination mailbox's
authority. That recipient need not appear in To or Cc:

| Field | Meaning |
| --- | --- |
| `version` | Selected Atmail protocol version; `1` for this profile. |
| `envelope` | An embedded envelope, using an open union initially listing `network.atmail.envelope`. |
| `envelopeCid` | CID link identifying the complete envelope, verified by the receiver. |
| `createdAt` | Datetime set when preparing this delivery record for its first publication. |
| `context` | Optional array of up to 32 exact ancestor envelopes, in ancestry order. Absent or empty supplies no context. |

Publish one delivery per distinct DID across To/Cc/Bcc. Only the cleartext envelope
is supported; unfamiliar envelope types are unsupported, not cleartext.

Every context envelope must match an `ancestors` entry by sender, message ID,
and envelope CID. Include an entry at most once. Context is flat: envelopes and
contents must not embed another `context`. Never substitute private `mail`
records or their recipient lists for envelopes.

Clients choose context separately for each recipient, favoring inclusion when
availability is uncertain. Previous addressing is not proof of receipt. Context
selection and recipient knowledge are client policy, not acknowledgements. Freeze
the chosen context with each prepared delivery; retries preserve its exact value.

Make every attachment in the envelope and context available through the delivery's
authorized Spaces blob path. Verify and retain all those bytes before completing
import. Invalid supplied context or unavailable required blobs reject the delivery;
do not silently strip them.
Apply count, byte, and record limits to the complete delivery (§5.5).

Context is forwarded by the current sender. A CID match checks content identity,
not the original author's authenticity. Retain context with this mail; do not
import it as separate authenticated mail, overwrite an independently received
original, or recreate a deleted mail/state pair. Clients may match an ancestor
against an independently authenticated copy they already have.

### 5.3 Stored mail and state

Each retained message pairs `network.atmail.mail` (envelope, private sent
recipients, provenance) with `network.atmail.state` (mutable organization
and publication metadata) in the owner's store.

#### 5.3.1 Record identity

The pair shares a key across its collections in the same store and owner repository:

```text
rkey = lowercaseHex(SHA256(DRISL-CBOR([senderDid, messageId])))
```

`senderDid` and `messageId` come from validated contents. Use the exact DID string
and the lowercase UUID message ID.
Self-addressed mail uses one pair for both roles.

#### 5.3.2 Mail record

`network.atmail.mail`:

| Field | Required | Meaning |
| --- | --- | --- |
| `envelope` | Yes | Original envelope, using an open union initially listing `network.atmail.envelope`, with all attachment blobs retained in the store. |
| `envelopeCid` | Yes | CID link identifying the exact envelope, calculated as in §5.1. |
| `storedAt` | Yes | Locally assigned datetime when this account first retained the message. |
| `received` | No | Provenance of the first completed mailbox import; absent until the message has been imported. |
| `recipients` | On a sent copy | Sender-private array of 1–100 recipient entries, each with a `did` and `role` (`to`, `cc`, or `bcc`). |
| `context` | No | Forwarded ancestor envelopes, retained with their blobs. Same matching, ordering, and aggregate attachment rules as a delivery. |

Set `recipients` during send (§10.3), only in the sender's own store. Each
`network.atmail.defs#sentRecipient` contains `did` and `role`. Include every
intended DID once, after publication to all of them is confirmed. Visible To/Cc
roles take precedence; only DIDs absent from both lists have role `bcc`. Never copy this private list
into envelopes, deliveries, or another account's store.

When `received` is present, all fields are required:

| Field | Meaning |
| --- | --- |
| `sender` | Sender DID authenticated during import, matching the envelope and source record author. |
| `deliveryUri` | Full `at:space/...` URI of the source delivery record. |
| `deliveryCid` | CID link identifying the exact source delivery record fetched. |
| `receivedAt` | Receiver-assigned datetime of the first completed import. |

On first import, retain the delivery's context. A sent copy may retain the union
of context supplied to its recipients, in ancestry order; validate this copy before
publication. Context is fixed at first retention. Duplicate deliveries and self-mail
merges preserve it rather than combining context from different imports.

Preserve `envelope`, `envelopeCid`, `context`, and `storedAt` for the copy's lifetime.
`recipients` and `received` may each be added once under record-CID CAS and are
then immutable. Only send completion adds `recipients`; only import adds
`received`. Self-mail uses the same pair for both (§5.3.4).

#### 5.3.3 Mail-state record

`network.atmail.state`:

| Field | Required | Meaning |
| --- | --- | --- |
| `read` | Yes | Boolean indicating whether this account has marked the message read. |
| `placement` | Yes | `inbox` for incoming mail or `outbox` for a saved outgoing copy. |
| `labels` | Yes | Up to 100 distinct fixed label names or custom label UUIDs (§5.8). |
| `notes` | No | Private plain-text notes, at most 64 KiB of UTF-8. |
| `sentAt` | On a sent copy | Datetime of the first confirmed publication, saved only after all intended deliveries are confirmed. |

Custom labels reference definitions in the same store (§5.8); fixed labels need
no records. Updates follow §10.

Default Inbox and Outbox views select their placement and exclude mail labeled
`archive`, `trash`, or `screen`. Labels do not change placement. Removing a label
restores visibility only if no other fixed label still excludes the message.

Outbox contains saved outgoing copies after all intended publications are
confirmed; it is not a pending-send queue. Placement `outbox` requires `sentAt`.
Set `sentAt` once at send completion and preserve it across label changes.

Default inbox order uses `received.receivedAt`, not the sender's date. Thread
membership, indexes, and previews are derived data outside the envelope.

#### 5.3.4 Creation and deletion

New incoming copies use `placement: inbox`. Recipient policy chooses initial
`read` and `labels`; unread with no labels is the default suggestion. Add `screen`
to set incoming mail aside for review. Import never sets `sentAt`.

After retaining all blobs, atomically commit content, initial state, and duplicate
bookkeeping. Only one initial import may commit per logical identity.

Self-import may precede or follow saving the sent copy. Match the exact envelope
before merging into the existing pair. Import adds first provenance without
resetting state. Send completion adds private `recipients` and `sentAt` in one
conditional batch, preserving `storedAt`, provenance, placement, read state,
labels, and notes. An existing value for either added field must match the
prepared value. A create collision retries as
a conditional merge; a changed envelope is a conflict.

Self-mail has one placement. Each path preserves the other's existing placement
and labels. If import wins, it remains in Inbox; if saving wins, it remains in
Outbox. Neither path
restores a deleted pair. Deletion suppression applies to both creation paths.
Repeated imports and copy-save recovery preserve existing organization and
provenance. Deletion follows §10.6; suppression survives content deletion (§7).

### 5.4 Delivery lifetime

Atmail imposes no receiver-enforced expiry, maximum delivery age, or clock-skew
window. `createdAt` is informational. Senders choose cleanup timing, perhaps one
week; an available delivery remains eligible for import after that time.

Cleanup removes transport records, not private sent or imported copies. Mail can
be missed if cleanup removes its source before import. Notification retries do
not restart retention or require rewriting the delivery (§6).

### 5.5 Version 1 limits

Protocol ceilings:

| Item | Limit |
| --- | --- |
| Subject | 256 grapheme clusters and 1,024 UTF-8 bytes. |
| Markdown `text` | 256 KiB of UTF-8. |
| Complete encoded delivery | 512 KiB, including envelope and metadata, excluding blob bytes. |
| Attachments | 10 positions across the envelope and context. |
| Each attachment | 25 MiB. |
| Aggregate attachments | 25 MiB across the envelope and context, counting every position. |
| Display filename | 255 UTF-8 bytes. |
| Visible recipients | 100 total across To and Cc. |
| `ancestors` and `context` | At most 32 entries each. |

Record sizes use canonical DRISL-CBOR, text sizes use UTF-8, and attachment sizes
count raw bytes. Header, attachment, and record bounds apply to unfamiliar bodies;
Markdown's text bound is type-specific. A send has at most 100 distinct To/Cc/Bcc
recipients. Enforce fetch bounds before unbounded allocation or rendering.

### 5.6 Draft record

Shared drafts use `network.atmail.draft`, keyed by lowercase UUIDv4 (`draftId`).
Direct sends need no draft (§10.3).

| Field | Required | Meaning |
| --- | --- | --- |
| `contents` | Yes | A direct reference to a `network.atmail.draft#contents` object, serialized without a `$type` discriminator. |
| `attachments` | Yes | Ordered native blob references retained in the store; empty when there are none. |
| `bcc` | Yes | Private array of resolved recipient DIDs; empty when there are none. |
| `createdAt` | Yes | Datetime when the draft was created. |
| `updatedAt` | Yes | Datetime of its last saved edit; not a conflict-ordering mechanism. |

Contents require `to`, `cc`, `subject`, `body`, and `files`; `ancestors` is optional. Headers, attachment indices, and the body union
follow §5.1. All recipient arrays may be empty. Limits are in §5.9.

Finalization adds `messageId`, `sender`, and message `createdAt`, preserving the
body and its type. Preserve unfamiliar bodies; they cannot be edited or sent
through a Markdown-only composer.

An existing draft is editable. Clients control send coordination and when to
delete it (§10.3); there are no draft lifecycle states or persistent markers.

### 5.7 Client-managed pending work

Pending publication, retries, cleanup, and diagnostics are client-managed.
Atmail specifies no queue record, takeover, portability, or background guarantee.

Keep the prepared envelope, per-recipient context, all attachment bytes, intended recipients, and exact
mailbox, version, delivery key, and value for each publication attempt. Preserve
any material needed for sending independently of later draft edits or deletion.
Keep what is needed to finish publication and save the sent copy, or until work
is abandoned.

Partial publication may leave recipients with mail and the sender without a
private copy. A crash or failed copy save may also leave fully published mail
without a copy. Draft existence or deletion does not report publication progress.
Neither a draft nor an absent sent copy authorizes automatic publication. Lost
client work must not trigger reconstruction or republication.

Retry a failed copy save independently of publication (§10.3). Copy deletion and
label changes do not recall deliveries; cleanup follows §5.4.

### 5.8 Label record

`state.labels` accepts these fixed strings and lowercase UUIDv4 custom label keys:

| Fixed label | Meaning |
| --- | --- |
| `archive` | Hide from the default Inbox or Outbox view, retaining the message. |
| `trash` | Schedule permanent deletion and hide from the default Inbox or Outbox view. |
| `screen` | Set incoming mail aside for review; valid only with `placement: inbox` and hidden from the default Inbox view. |

Fixed labels need no `network.atmail.label` records and cannot be renamed or
redefined. They may coexist with each other and with custom labels. Removing
`screen` releases mail from review; other labels may still keep it hidden.
Trash scheduling follows §10.6.

`network.atmail.label` defines a custom label under a lowercase UUIDv4 key (so that renames won't require mass updates to mail):

| Field | Required | Meaning |
| --- | --- | --- |
| `name` | Yes | Nonblank display name, at most 64 grapheme clusters and 256 UTF-8 bytes. |
| `color` | No | Lowercase `#rrggbb` color hint; omission lets the client choose its default. |

Names must contain a non-whitespace character; duplicates are allowed. Colors
match `^#[0-9a-f]{6}$`. Label lifecycle is defined in §10.4.

### 5.9 Private-record limits

| Item | Limit |
| --- | --- |
| Label name | Nonblank; 64 grapheme clusters and 256 UTF-8 bytes. |
| Labels on one message | 100 distinct entries total, including fixed labels and custom label UUIDs. |
| Private notes | 64 KiB (65,536 bytes) of UTF-8. |
| Draft subject, Markdown text, filenames, attachments, and ancestry | The corresponding message field and attachment limits in §5.5. |
| Distinct draft recipients | 100 across To, Cc, and Bcc; zero allowed in a draft. |
| Sent-copy `recipients` | 1–100 distinct DIDs with To/Cc/Bcc roles. |
| Each saved draft recipient array | 100 entries. |

Drafts also obey §5.5, including visible To/Cc totals. Dangling label references
count toward the array limit until removed.

Whole-record ceilings:

| Record | Maximum |
| --- | --- |
| `network.atmail.label` | 4 KiB (4,096 bytes). |
| `network.atmail.state` | 128 KiB (131,072 bytes). |
| `network.atmail.mail` | 1 MiB (1,048,576 bytes). |
| `network.atmail.draft` | 1 MiB (1,048,576 bytes). |

Measure complete canonical DRISL-CBOR records, including metadata and unknown
fields but excluding blob bytes. Field and record bounds both apply. Reject
oversized edits without truncation. Atmail sets no collection-count quotas.

### 5.10 Lexicon schemas and conformance fixtures

The [Lexicons](../lexicons/network/atmail) encode the field contracts. Additional
Atmail checks cover uniqueness, attachment coverage and totals, envelope CIDs,
derived keys, delivery-plan consistency, and record sizes.

The [conformance runner](../conformance/README.md) exercises value and encoding
rules. Transaction and lifecycle fixtures require an implementation harness;
their diagnostic labels are not RPC errors.

### 5.11 Bookkeeping records

The store owner writes three private bookkeeping collections in its store. They
hold retention and publication knowledge that must survive restarts and
migration. They never appear in envelopes, deliveries, or another account's store.

| Collection | Key | Fields |
| --- | --- | --- |
| `network.atmail.adapter.retention` | Mail key (§5.3.1). | `version` (1), `sender`, `messageId`, `recipient`, `status` (`retained` or `deleted`). |
| `network.atmail.adapter.publicationAttempt` | CID string of the DRISL-CBOR map `{uri}`, where `uri` is the delivery URI. | `version` (1), `uri`, `cid` (CID string of the delivery record value). |
| `network.atmail.adapter.publication` | Same as the attempt. | `version` (1), `uri`, `cid`, `confirmedAt`. |

First retention creates `mail`, `state`, and a `retained` marker in one atomic
batch (§5.3.4). A `retained` marker without its `mail`/`state` pair is an
inconsistent store, not permission to recreate the pair. Permanent deletion
replaces the marker with `deleted` in the deletion batch (§10.6). A `deleted`
marker suppresses import of that key (§7).

A sender writes the attempt record before it publishes a delivery and the
confirmation after its host confirms the delivery. Both are immutable. An attempt
without a confirmation and an absent delivery is an uncertain publication: do not
publish again (§7). These records do not schedule sends; pending work remains
client-managed (§5.7).

All three records are portable with the store (§10).

## 6 Delivery sequence

1. Finalize the envelope and prepare client-managed pending work (§10.3).
2. Discover each recipient, select a version, and check limits (§3). Publish one
   delivery per distinct DID with accessible blobs, retaining exact retry details.
3. After every intended publication is confirmed, retain the envelope and blobs
   in the sender's store and atomically save the sent copy (§10.3).
4. Independently, recipients synchronize mailbox spaces. Apply provenance,
   mailbox, schema, CID, limit, and admission checks; ignore invalid or unwanted
   mail. Retain the envelope and blobs, atomically committing the pair and
   duplicate bookkeeping (§5.3). Send no receipt.
5. Apply optional sender cleanup (§5.4).

Use [Spaces notifications and recovery][spaces-notifications]. Atmail adds no
notification RPC or periodic republication. A missed notification does not require
a new delivery or record rewrite. There are no receipts, receipt acknowledgements,
return mailboxes, or delivery-status queries.

## 7 Publication state and cleanup

Per-recipient outcomes are local state, not synchronized records:

| State | Meaning |
| --- | --- |
| Queued | Publication is planned, but the sender has not confirmed its host stored the delivery. |
| Published | The sender's host stored the delivery. It remains available until removed, subject to Spaces access and account lifecycle rules. This does not confirm recipient receipt. |
| Removed | The transport record was removed by the sender or its cleanup service. The recipient may already have retained a copy. |
| Failed | A definite error prevented publication and the sender stopped attempting it. This does not report a recipient's decision. |

Publication may be presented as sent, not as recipient delivery, reading, or
rejection. Save the sent copy only after all intended publications are confirmed
(§10.3); partial and uncertain results remain client-managed.

Retry only to establish initial publication after failure or uncertainty, using
the original delivery identity and value. Do not republish known publications
to prompt delivery, or recreate deliveries removed by cleanup. A deliberate new
send uses a new message ID.

Import deduplication uses:

```text
(sender DID, message ID, recipient DID)
```

Repeated encounters must not duplicate mail, replace accepted content, or
resurrect deleted copies. Retain portable suppression knowledge after content
deletion; existing import state may suffice without a separate tombstone.
Import and suppression state must recover together after crashes. No replay
window or expiry protocol is required.

## 8 Retention and authenticity

### 8.1 Retention contract

Atmail retention uses ordinary Spaces storage and synchronization, without a
new transfer API. It applies to deliveries addressed through the recipient's
mailbox, not unrelated private data:

- Sending authorizes the addressed recipient to retain an independent private
  envelope, supplied context, and attachment copy. Complete durable import establishes that copy;
  it produces no acknowledgement.
- Sender edits, cleanup, deactivation, or deletion cannot alter or invalidate
  imported copies.
- Each recipient controls its own retention. Deletion synchronizes within that
  store and does not delete other participants' copies.
- Delivery does not authorize public redistribution or retention by unrelated
  applications.
- Forwarding creates a new message from the forwarding account. Any future recall
  is a request, not guaranteed erasure.

### 8.2 Ownership and deletion

| Event | Atmail behavior |
| --- | --- |
| Sender removes the delivery or required blobs before they are copied | Delivery may be missed. The sender does not learn whether a concurrent import completed. |
| Delivery record is deleted after a complete import | Remove transport copies; the recipient retains the mail in their store. |
| Sender deactivates or deletes their account | Already imported mail remains readable in recipients' stores. |
| Recipient deletes their mailbox space | Stop delivery through that space and clear its synchronized transport state; imported mail remains in the separate store. |
| Recipient deletes a received message | Remove that store copy and its synchronized copies; other participants' copies remain. |
| Recipient deletes their store or account | Delete mail owned by that store and its synchronized copies; other participants' copies remain. |

### 8.3 Authenticity

Retained provenance is evidence of what the importer authenticated, not a
transferable sender signature. Atmail uses [Spaces authenticity][spaces-auth];
transferable signatures require a separate profile.

## 9 Privacy and abuse controls

Bcc privacy covers payloads, client-visible publication state and logs, thread
views, and attachment access. Do not expose private recipients or pending work
to other recipients. This profile does not hide plaintext or routing from hosts.

Receivers must support blocking, per-account and per-host rate limits, size limits,
and bounded fetch concurrency. Unknown senders may receive the `screen` label;
screened mail has the same retention contract as other imported mail.

Disable raw HTML, unsafe link schemes, attachment execution, and automatic external
image or tracking-resource loads. Filenames are display metadata, not filesystem
paths; fetches must prevent access to private network resources. Unknown body
handling follows §5.1.

## 10 Portability and multiple clients

Spaces handles PDS migration. Atmail requires portability of current mail and
blobs, retained context, private sent recipients, saved drafts, labels, mail state, and
import-suppression bookkeeping, preserving exact values.

Pending work is excluded (§5.7); replacements must not reconstruct deliveries
from retained metadata. No mutation history, superseded values, client sessions,
or credentials are required. Multiple importers must coordinate to satisfy §5.3.

### 10.1 Online updates

Edit shared state online using CAS (§10.2), preserving unrelated and unknown
fields. On conflict, refresh and allow user review before reapplying. Do not
automatically merge conflicting edits or replay offline mutations.

Retain unsaved buffers locally if needed, but do not automatically apply them to
refreshed state after reconnection. No causal clocks or conflict branches are
required.

### 10.2 Conditional writes and recovery

Atmail expects future per-record CID CAS within atomic
[`com.atproto.space.applyWrites`][space-apply-writes] batches. The reviewed API
lacks it; exact request fields and errors remain open (§13). Atmail defines no
guard records or provisional wire fields beyond the bookkeeping records in §5.11.

Use create-only writes for new records and CID-conditional update-only or delete
operations for existing records. A missing record or mismatched CID must reject
the entire same-space, same-writer batch, including after internal transaction
retries. Commit related import and deletion bookkeeping in that batch.

Records use whole-record CID CAS without revision fields. Unchanged contents
keep the same CID; returning to an earlier value restores its CID. CAS compares
current contents and does not detect intervening changes that were undone.

Preserve prepared values and expected CIDs across retries. Reconcile
ambiguous outcomes from current records and retained operation details; never
silently rebase an old action onto a fresh CID. Synchronization and full-state
recovery follow [Spaces][spaces-recovery].

### 10.3 Drafts and sending

Saved-draft edits and deletion follow §§10.1–10.2. Keep To/Cc/Bcc consistent as
one group and file descriptions with their indexed blobs as another; do not
automatically union recipient lists or merge attachments independently of
descriptions.

Clients control send coordination, retry recovery, and when to delete a draft.
Atmail defines no draft send claim or exclusive-send guarantee. Draft deletion
and delivery publication are separate operations.

For every send:

1. Validate content, resolved DIDs, and blobs; require 1–100 distinct recipients.
   Generate a fresh message ID and creation time, set the sender DID, and compute
   `envelopeCid` and the retained key. Keep the prepared material locally (§5.7).
2. Publish all intended deliveries with their blobs, resolving uncertain results
   against the original identities and values (§7). Keep partial, failed, or
   uncertain progress locally; do not save a sent copy yet.
3. Once every publication is confirmed, retain all blobs in the sender's store
   and atomically create `mail`/`state`. Mail has private `recipients` and no
   `received`; state has `read: true`, `placement: outbox`, empty `labels`, and
   `sentAt` set to the first confirmed publication time.

Reconcile a copy-save collision or uncertain result by matching mail identity,
exact envelope CID, private recipients, and `sentAt`, preserving later
organization and provenance. A matching pair completes the save without further
publication. If the pair is absent, retry creation only when no copy-save attempt
could have committed and deletion suppression permits it. Otherwise stop
automatic continuation: the copy may have been committed and deleted. Missing
mail never proves that publication failed. A deliberate new send uses a fresh
message ID. Self-import and copy-save races follow §5.3.4.

### 10.4 Labels and placement

Label and placement edits follow §10.1 and preserve unrelated state. Archiving,
trashing, and screening add their fixed label without changing placement; undoing
them removes that label. Default views follow §5.3.3.

Deleting a custom label hides its memberships without deleting mail. Dangling
references may be pruned during later edits. Recreating a name uses a fresh UUID and does not
restore old memberships.

### 10.5 Read state

Read state is private and per message. Thread indicators derive from current
messages; marking a thread read affects only messages already known.

Automatic mark-read uses the CID observed at display time. On a CID mismatch,
discard the action without retrying against fresh state. An explicit read/unread
action that leaves contents unchanged does not invalidate an earlier observation.

Background fetching does not mark existing mail read. Import policy may set the
initial flag (§5.3.4). Offline reading queues no state change.

### 10.6 Deletion

Permanent deletion atomically removes `mail` and `state` conditional on both
CIDs, preserving suppression knowledge (§7). Reject stale work that would recreate
them. The `trash` label schedules this deletion under client or service policy;
Atmail specifies no fixed delay or shared deletion deadline. Removing `trash`
prevents scheduled deletion while the label is absent. A scheduled deletion
must observe `trash` in the current state and condition the whole deletion batch
on that state's CID and the mail CID. On a CID mismatch, discard the deletion
and re-evaluate current labels and policy before scheduling again. If the entire
state returns to the value observed by an earlier job, that job may succeed;
re-adding `trash` does not guarantee a new deletion delay.

Trashing or deleting a sent copy does not recall deliveries or affect recipient
copies. Pending publication remains client-managed (§5.7).

Delete drafts and custom labels using record-CID CAS (§10.2). They leave no
lifecycle markers. Clients handle ambiguous operations and delayed-create retries.

### 10.7 Current-state cleanup

Retain current records and mail import-suppression state.
Superseded values and unreferenced blobs may be discarded. No mutation history,
writer registry, replica-retirement protocol, or guard-record compaction is required.

## 11 Group extensions

### 11.1 Shared inboxes

A group profile would use a group DID and dedicated mail modality space, with
grants for reading, replying, assignment, and administration. External mail needs
a gateway or extension to the [member-writer policy][group-access]. Readers must
be entitled to the whole inbox; narrower access requires separate boundaries.

Gateways must preserve external-sender provenance. Group replies require group
account authority. Administrative audit trails should identify the acting member
without exposing that identity to external recipients by default.

### 11.2 Mailing lists

A list profile should distinguish subscriber deliveries from archive access.
Removal stops future delivery; retained copies follow §8. Joining must not disclose other
subscribers' private mail or Bcc metadata.

## 12 Architecture tradeoffs

Atmail combines sender-hosted transport with recipient-owned archives. Independent
retention costs a copy per recipient; delivery remains dependent on source
availability until import completes. Shared conversation spaces would require
additional mechanisms for independent retention and Bcc.

## 13 Open decisions

1. **Publish and verify.** Publish the Lexicons and run transaction/lifecycle
   fixtures against an implementation (§5.10).
2. **Spaces CAS.** Confirm request fields, conflict errors, and atomic stale-batch
   rejection (§10.2).
3. **Group profile.** Define external-mail access, grants, gateway provenance, and
   subscriber history (§11), independently of the personal profile.

E2EE, transferable signatures, and SMTP need separate profiles.

## 14 Initial verification scenarios

Run the [value fixtures and integration scenarios](../conformance/README.md).
Atmail-specific coverage includes:

| Area | Required coverage |
| --- | --- |
| Discovery (§3) | Version selection and retry pinning; absent versus unavailable declarations; cache refresh; effective advertised limits. |
| Publication (§§5.4, 6–7) | Per-recipient failures and uncertain writes; notification loss without republication; cleanup before or after import; no invented delivery result. |
| Import (§§5.3, 7) | Deterministic keys, complete blob retention, atomic state and suppression; competing importers and policy-selected initial state; duplicates preserve organization and provenance; no resurrection after deletion. |
| Stored mail (§5.3) | Self-mail uses one pair; private recipients and Bcc survive cleanup; Inbox/Outbox placement, fixed-label filtering, preserved `sentAt`, and trash/restore behavior. |
| Content (§§5.1–5.2, 5.5, 5.9) | Canonical envelope identity; ancestry truncation; per-recipient context with one envelope CID; forwarded provenance; attachment coverage and retention; unknown bodies; Bcc privacy; aggregate limits; unchanged retained content. |
| Shared state (§§10.1–10.6) | Record-CID CAS; unchanged or restored state may reuse a CID, while different current contents reject old writes; draft and label edits/deletion; fixed/custom labels, recreation, and dangling memberships. |
| Sending (§10.3) | Draft send coordination is client-managed; all deliveries precede copy saving; partial failures, copy-save failures, and uncertain commits never republish confirmed deliveries. |
| Lifecycle (§§8, 10.6–10.7) | Draft and label deletion leave no lifecycle markers; missing-record updates fail; copy deletion never recalls deliveries; independent copies survive source deletion. |
| Portability (§§5.7, 10) | Current values, blobs, private recipients, and import knowledge survive migration; pending work is not reconstructed from retained metadata. |

[spaces]: https://github.com/bluesky-social/proposals/blob/main/0016-permissioned-data/README.md
[spaces-auth]: https://github.com/bluesky-social/proposals/blob/main/0016-permissioned-data/README.md#commit-authenticity
[groups]: https://tangled.org/atmospheregroups.org/spec/blob/main/spec.md
[group-access]: https://tangled.org/atmospheregroups.org/spec/blob/main/spec.md#roles--access
[commonmark]: https://spec.commonmark.org/0.31.2/
[space-apply-writes]: https://github.com/bluesky-social/atproto/blob/permissioned-data/lexicons/com/atproto/space/applyWrites.json
[spaces-recovery]: https://github.com/bluesky-social/proposals/blob/main/0016-permissioned-data/README.md#full-state-recovery
[spaces-notifications]: https://github.com/bluesky-social/proposals/blob/main/0016-permissioned-data/README.md#write-notifications
