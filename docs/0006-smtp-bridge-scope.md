# 0006: SMTP bridge scope

Status: scoped. Decisions in §15 are made. Date: 2026-11-30.
Related: [spec](../specs/README.md) §1, §5, §8.3, §9, §11, §13;
[0001](0001-go-server-design.md); [0004](0004-m2-plan.md); [0005](0005-m3-plan.md).

## 1 Purpose

Atmail reaches only accounts that publish an Atmail declaration. Most people who
receive mail use SMTP. Without a bridge, an Atmail user cannot write to them, and
they cannot write to the Atmail user.

This document scopes a bridge between Atmail and SMTP mail. It states the
constraints that Atmail version 1 sets, the components, the flows in each
direction, the protocol additions, the risks, and the gaps. It does not specify
the implementation.

The spec makes SMTP a separate future profile (§1, §13). Version 1 must not
advertise SMTP capability. This document is the input to that profile.

## 2 Terms

| Term | Meaning |
| --- | --- |
| Bridge | The service that converts mail in both directions. It is an Atmail client and an SMTP server and client. |
| Bridge operator | The party that runs the bridge, its domain, and its PDS accounts. |
| Bridge domain | The DNS domain of the bridge's email addresses, for example `bridge.example`. |
| Bridged user | An Atmail account that registers with the bridge. |
| External correspondent | A person or system that uses SMTP and has no Atmail account. |
| Bridge address | The email address of a bridged user, at the bridge domain or at a custom domain. |
| Inbound | SMTP mail from an external correspondent to a bridged user. |
| Outbound | Atmail mail from a bridged user to an external correspondent. |
| Origin data | Facts about the original email that the bridge records: address, display name, RFC 5322 `Message-ID`, `Date`, and authentication results. |

## 3 Constraints from Atmail version 1

Each constraint below comes from the spec or from the conformance fixtures. The
bridge design must satisfy all of them, or the profile must change them.

| # | Constraint | Source | Effect on the bridge |
| --- | --- | --- | --- |
| C1 | `contents.sender` must equal the DID that wrote the delivery. Receivers reject other deliveries with `SenderMismatch`. | §5.1, fixture `authenticated-author-mismatch` | Inbound mail cannot claim an email address as sender. The writer must be a DID that the bridge controls. |
| C2 | `to` and `cc` hold DIDs only. | §5.1 | An email address cannot appear in `to` or `cc`. |
| C3 | `messageId` is a lowercase UUIDv4. | §5.1 | RFC 5322 `Message-ID` values do not fit. The bridge maps them. |
| C4 | `ancestors` entries need `sender`, `messageId`, and `envelopeCid`. | §5.1 | `In-Reply-To` and `References` convert only for messages that the bridge saw before. |
| C5 | The only defined body is `network.atmail.markdown`. Clients disable raw HTML. | §5.1, §9 | HTML mail converts to text, or needs a new body type that clients learn. |
| C6 | Delivery 512 KiB without blobs; Markdown text 256 KiB; 10 attachments; 25 MiB each and in total; subject 256 graphemes and 1,024 bytes; filename 255 bytes; 100 recipients. | §5.5 | Some email does not fit. Senders must not truncate or drop content silently (§3.4). |
| C7 | Unknown fields in the envelope and in bodies are valid and preserved. The envelope CID covers them. | §5.1, fixture `unknown-fields-preserved` | The bridge can carry origin data in extension fields. Clients that do not know the fields ignore them. |
| C8 | Spaces authenticity proves which DID wrote a delivery. It is not a transferable signature. | §8.3 | An Atmail recipient can verify that the bridge wrote inbound mail. It cannot verify the external sender. Origin data is the bridge's assertion. |
| C9 | Mailbox spaces allow public writes. | §4 | The bridge needs no grant to deliver inbound mail. Consent must come from registration, not from the protocol. |
| C10 | Hosts see plaintext. | §9 | The bridge operator reads all bridged mail. |
| C11 | Bcc stays out of the envelope and out of other recipients' deliveries. | §5.1, §9 | External Bcc recipients must not appear in data that other recipients receive. |
| C12 | Delivery is best effort, without receipts. | Introduction | SMTP bounces have no Atmail equivalent. The bridge must report them as mail. |
| C13 | Gateways must preserve external-sender provenance. | §11.1 | Origin data is mandatory, not optional. |

## 4 Architecture

```text
                 SMTP (port 25)                          Spaces XRPC
External MTAs ─────────────► Inbound SMTP ─┐       ┌──► recipient mailboxes
                                           ├─ Core ─┤
External MTAs ◄───────────── Outbound SMTP ┘       └─── bridge mailboxes (sync)
                                   │
                              Bridge database
```

| Component | Function |
| --- | --- |
| Inbound SMTP | Accepts mail for the bridge domain and registered custom domains. Applies TLS, size limits, SPF, DKIM, DMARC, and ARC checks. Queues accepted mail durably before it replies `250`. |
| Core | Converts MIME to Atmail and Atmail to MIME. Holds the address directory and the message map. Applies abuse controls. |
| Atmail client | The Go `atmail` package (M2, M3). Sends inbound mail as deliveries. Syncs bridge mailboxes to find outbound mail. |
| Outbound SMTP | Signs with DKIM. Delivers to MX hosts with MTA-STS. Retries from a durable queue. Receives bounces. |
| Bridge database | Registrations, addresses, the message map, both queues, the suppression list, and rate counters. |
| Bridge PDS | Hosts the DIDs that the bridge writes as. The identity model (§5) sets how many. |

The bridge is a separate program from `atmaild`. It uses the same library.

## 5 Identity model

Constraints C1 and C2 force a choice. An external correspondent needs a DID, or
Atmail needs new fields. Two models meet the constraints.

### 5.1 Model A: one bridge DID and extension fields

The bridge has one DID, one mailbox, and one store.

- Inbound: the bridge DID is the sender. Origin data goes in an envelope
  extension.
- Outbound: the Atmail user puts the bridge DID in `to` and lists external
  addresses in an envelope extension. External Bcc goes in an extension of the
  delivery to the bridge only, which no other recipient receives (C11).

| Property | Result |
| --- | --- |
| Accounts | One. |
| Existing clients, inbound | Show every email as from the bridge. The real sender is visible only to clients that read the extension. |
| Existing clients, outbound | Cannot compose to an email address. Clients need new compose support. |
| Threading | Every external correspondent shares one Atmail sender DID. |
| Blocking | A user cannot block one external sender with Atmail blocking. Blocking the bridge blocks all email. |
| Privacy | External addresses are not public. |

### 5.2 Model B: one DID per external correspondent

The bridge creates a DID for each external address it handles, on the bridge
PDS. Each DID has a mailbox and a declaration. Matrix bridges use the same
pattern ("puppet" accounts).

- Inbound: the correspondent's DID writes the delivery. It is the sender (C1).
- Outbound: the Atmail user sends to the correspondent's DID like any other
  recipient. The bridge syncs that DID's mailbox and relays the mail.

| Property | Result |
| --- | --- |
| Accounts | One per external address. The bridge PDS must allow this volume. |
| Existing clients, inbound | Show a distinct sender per correspondent. Origin data still names the address. |
| Existing clients, outbound | Work without change once the user has the correspondent's DID or handle. |
| Threading | Each correspondent has a stable DID. Ancestors convert normally. |
| Blocking | Atmail blocking works per correspondent. |
| Privacy | DID documents and handles are public. A handle that contains the email address publishes it. A hashed identifier does not, but a handle then does not show the address. |

### 5.3 Recommendation

Model B for the first release. It meets C1 and C2 with no change to Atmail
clients, and blocking and threading work per correspondent. Use hashed DID
identifiers, so the public DID does not reveal the address (gap B6). Put the
address only in origin data, which only recipients receive.

Model B costs more to operate. Decision D1 in §15 selects it.

## 6 Addressing

### 6.1 Bridge addresses for Atmail users

| Option | Example | Problem |
| --- | --- | --- |
| Handle-derived | `alice.bsky.social@bridge.example` | Handles change. Dots in the local part are legal but unusual. Long handles approach the 64-octet local-part limit (RFC 5321). |
| Chosen alias | `alice@bridge.example` | Needs a first-come registry and squatting rules. |
| Custom domain | `alice@alice.example` | The user publishes MX and DKIM records that point at the bridge. The bridge verifies them. |

The address directory keys on the DID, never on the handle. A handle change does
not change the address. Decision D2 selects the default form.

### 6.2 Addressing external correspondents from Atmail

Under model B, the user needs the correspondent's DID. Options:

- The bridge resolves a pseudo-handle, for example
  `bob.at.example.com.bridge.example`, to the correspondent's DID. This handle
  reveals the address in DNS lookups and logs (gap B6).
- The client asks the bridge through an authenticated lookup, and the bridge
  returns the DID. This needs a bridge API and client support.

## 7 Inbound flow (SMTP to Atmail)

1. Accept the SMTP connection. Offer STARTTLS. Reject open relaying: accept only
   addresses of registered users.
2. Enforce an SMTP size limit (RFC 1870 `SIZE`) that matches the effective
   Atmail limits of the recipient. Reject larger mail during the transaction,
   not after.
3. Evaluate SPF (RFC 7208), DKIM (RFC 6376), DMARC (RFC 7489), and ARC
   (RFC 8617). Record the results as origin data.
4. Apply abuse controls (§10). Reject or mark the mail. Atmail allows the
   `screen` label for unknown senders (§9).
5. Write the message to the durable inbound queue. Then reply `250`. After this
   point, a failure needs a bounce (gap B9).
6. Parse MIME (RFC 2045 to 2049, RFC 5322, RFC 6532). Decode the subject
   (RFC 2047).
7. Select the body: `text/plain` first; else HTML converted to text with
   scripts, styles, and remote resources removed. Escape Markdown syntax in the
   text, so email text does not render as Markdown (gap B4).
8. Convert attachments to blobs. Apply C6. Handle inline images (`cid:` parts)
   as attachments.
9. Generate a UUIDv4 `messageId`. Store the map from the RFC 5322 `Message-ID`
   to the sender DID, `messageId`, and envelope CID.
10. Convert `In-Reply-To` and `References` to `ancestors` through the message
    map. Drop references that the map does not hold.
11. Resolve the sender DID (model B: create it if new). Send the delivery with
    the `atmail` library: `Send` with origin data in the envelope extension.
12. Mark the queue entry done when the send completes. Resume a stopped send
    with its checkpoint (M2). Never send twice.

## 8 Outbound flow (Atmail to SMTP)

1. Sync the bridge mailboxes with `SyncMailbox` (M3). Under model B, there is
   one mailbox per correspondent DID.
2. Import each delivery. The writer DID is the authenticated Atmail sender (C8).
3. Require the sender to be a registered bridged user in good standing. Do not
   relay for other DIDs (gap B10).
4. Build the MIME message:
   - `From`: the sender's bridge address.
   - `To` and `Cc`: email addresses for correspondent DIDs. Atmail DIDs that are
     not bridged have no address (gap B11).
   - Bcc: the external recipients from the private delivery data only.
   - `Message-ID`: `<uuid@bridge-domain>`. Store it in the message map.
   - `In-Reply-To` and `References`: from `ancestors` through the message map.
   - Body: Markdown text as `text/plain; charset=utf-8`. An HTML alternative is
     optional (decision D4).
   - Attachments: fetch blobs with the read client and attach them.
   - `Auto-Submitted` and loop headers per RFC 3834 for bridge-generated mail.
5. Sign with DKIM for the From domain (§8.1). A custom domain needs a DKIM key
   that the user delegates to the bridge.
6. Queue and deliver. Look up MX records. Apply MTA-STS (RFC 8461) and DANE where
   published. Retry with backoff for transient failures.
7. On a permanent failure or a bounce (RFC 3464), send an Atmail message from the
   bridge postmaster DID to the sender. Atmail has no receipts (C12).
8. Add hard-bouncing addresses to the suppression list.

### 8.1 Sending reputation

The bridge runs its own outbound relay. A new relay has no IP or domain
reputation, so these controls start with the first message.

| Control | Rule |
| --- | --- |
| Warm-up tiers | A new bridged user gets low limits for 14 days. Week 1: 2 messages per hour, 10 per day. Week 2: 10 per hour, 50 per day. The standard limits apply from day 15. |
| Automatic pause | Pause a user or a custom domain when its bounce rate is more than 5 percent, or its complaint rate is more than 0.08 percent, over 24 hours. Send the user a postmaster message. The operator reviews the account and resumes it. |
| Two DKIM signatures | Sign custom-domain mail two times: `d=` the custom domain, for DMARC alignment, and `d=` the bridge domain, so provider feedback comes to the bridge. Sign bridge-domain mail one time. |
| Feedback attribution | Add a `Feedback-ID` header with an opaque account ID. The header never contains a DID, a handle, or an address. |
| Provider feedback programs | Register the bridge domain and sending IPs with Gmail Postmaster Tools, Microsoft SNDS and JMRP, and Yahoo CFL. Do this before P2 sends to real users. |
| Inbound reports | Accept delivery status notifications (RFC 3464) and complaint reports (RFC 5965) on port 25. Find the account through the message map and the `Feedback-ID`. Count the report against that account. A complaint adds the address to the suppression list. |
| DKIM key rotation | Rotate each domain's DKIM key on a schedule. Publish the new selector before the bridge signs with it. Remove the old selector after mail signed with it is delivered. |
| Event log | Record each send, bounce, complaint, pause, and resume as an event. Events contain no subjects, bodies, or addresses. The abuse rules read the events. |

## 9 Fidelity

| Email feature | Atmail result |
| --- | --- |
| `From` display name and address | Origin data. Model B also sets the correspondent DID's profile name. |
| `Reply-To` | No equivalent. Store in origin data. Outbound replies must honor it (gap B12). |
| `Sender`, `Resent-*` | Origin data only. |
| `To`, `Cc` | Correspondent DIDs (model B) plus origin data with the original addresses, including addresses of other bridged users. |
| `Bcc` | Not visible in received email, so nothing to convert. Outbound Bcc is private delivery data. |
| `Date` | Origin data. `createdAt` is the bridge's time. Atmail treats `createdAt` as untrusted (§5.1). |
| `Message-ID`, `In-Reply-To`, `References` | Message map (§7, §8). |
| `multipart/alternative` | `text/plain` part. HTML only when no plain part exists. |
| HTML-only mail | Converted text. Layout and images are lost (gap B4). |
| Inline images | Attachments. They count toward C6. |
| More than 10 attachments, or over 25 MiB | Does not fit C6 (decision D5). |
| Character sets | Convert to UTF-8. Reject undecodable parts with a bounce. |
| S/MIME and OpenPGP | Signed: keep the signature part as an attachment; the signature does not verify after conversion. Encrypted: pass the ciphertext as an attachment. Atmail has no E2EE profile (§1). |
| Read receipts (`Disposition-Notification-To`) | Ignore. Atmail has no receipts. |
| Mailing lists (`List-*`) | Deliver as normal mail. The list profile is future work (§11.2). Keep `List-Unsubscribe` in origin data. |
| Auto-replies | Detect with `Auto-Submitted` and `Precedence`. Never auto-reply to them. |
| Calendar invitations (`text/calendar`) | Attachment. No body type exists. |

## 10 Security and abuse

The spam and abuse audit, [0007](0007-spam-audit.md), lists each vector in detail.
The table below is the summary.

| Risk | Control |
| --- | --- |
| Inbound spam into Atmail | SPF, DKIM, DMARC, and reputation checks; per-sender and per-domain rate limits; the `screen` label; user block lists; a reject path before `250`. |
| The bridge as a spam source | Registered users only; warm-up tiers for new users; per-DID and per-domain rate limits; automatic pause on bounce and complaint rates; complaint feedback loops; suspension (§8.1). |
| Open relay | Accept only registered recipient addresses. Relay outbound only for registered senders. |
| Backscatter | Reject during the SMTP transaction when possible. Bounce only to DMARC-aligned senders after acceptance. |
| Header injection | Reject CR and LF in every value that becomes a header, including subjects, names, and filenames. |
| MIME bombs | Limit nesting depth, part count, and decoded size before decoding. |
| HTML and links | Remove scripts, styles, forms, and remote resources. Atmail disables raw HTML (§9). |
| Private network access | Fetch nothing that mail names. Use `safehttp` for Atmail reads. |
| Operator access | The operator reads all bridged mail (C10). State this at registration. Logs carry no subjects, bodies, addresses, or filenames, as in design §9.3. |
| Address enumeration | Return the same SMTP result for unknown and unregistered addresses where the abuse policy allows it. |
| Account takeover | A stolen Atmail session can send email as the user. Registration and sending need the same authentication as `atmaild` (M4). |

## 11 Registration and consent

1. The user authenticates to the bridge with atproto OAuth (as M4).
2. The user selects an address form (§6.1). A custom domain needs DNS
   verification:
   - Domain control: the user's handle is the domain, or a TXT record at
     `_atproto.<domain>` names the user's DID, or the user publishes a TXT
     challenge.
   - MX: points at the bridge.
   - SPF: present, without `+all`.
   - DKIM: a `v=DKIM1` record for each selector the bridge issues.
   - DMARC: present, with `p=quarantine` or `p=reject`.

   The bridge checks these records again every hour. A failed check stops
   sending for the domain until the records pass. Inbound mail continues.
3. The bridge records the registration. A public registration record in the
   user's repo is optional (gap B13): it lets other tools discover the bridge
   address, and it also publishes that the user uses email.
4. The user can leave. The bridge stops both directions, keeps the address
   reserved for a period, and deletes queue data.

Registration is the only consent signal. Mailbox public writes (C9) do not imply
consent to receive email.

## 12 Bridge data

| Data | Lifetime |
| --- | --- |
| Registrations and addresses | While registered, then a reservation period. |
| Correspondent DIDs (model B) | Indefinite. DIDs are permanent identifiers. |
| Message map | Long enough for replies. Threading breaks for older messages (gap B7). |
| Inbound and outbound queues | Until delivered or bounced, then deleted. |
| Suppression list | Until the address is confirmed valid again. |
| Rate and reputation counters | For the 24-hour pause window and the 14-day warm-up. |
| Event log | Set by the operator. Events contain no mail content. |
| Authentication results | In origin data only. Not kept separately. |

## 13 Protocol additions

A separate SMTP profile defines these. Names are proposals.

| Lexicon | Kind | Purpose |
| --- | --- | --- |
| `network.atmail.smtp.origin` | Object in an envelope extension | Original `From`, display name, `Reply-To`, `Message-ID`, `Date`, `To` and `Cc` addresses, authentication results, and the bridge DID that asserts them. |
| `network.atmail.smtp.recipients` | Object in an envelope extension (model A only) | External `To` and `Cc` addresses on outbound mail. |
| `network.atmail.smtp.bcc` | Object in a delivery extension (model A only) | External Bcc addresses, only in the delivery to the bridge. |
| `network.atmail.smtp.registration` | Optional public record | The user's bridge address and the bridge DID. |

Version 1 does not name a field for extensions or say how a profile marks them
(gap B1).

## 14 Gaps

| # | Gap | Resolution needed |
| --- | --- | --- |
| B1 | Version 1 accepts unknown fields but defines no extension naming or placement. Two profiles could collide. | Spec: an extension convention, for example NSID-keyed fields. |
| B2 | Origin data is the bridge's claim (C8). A client cannot tell a trusted bridge from a DID that writes fake origin data. | Profile: clients trust origin data only from bridge DIDs the user registered with, or that a labeler marks. |
| B3 | No client displays origin data. | Client work in the SDK, the demo UI, and `atmaild`. |
| B4 | Email text is not Markdown. HTML-only mail loses layout. | Decision D4. Possibly a plain-text or sanitized-HTML body type in a later profile. |
| B5 | Email that exceeds C6 has no lossless path. | Decision D5. |
| B6 | Model B correspondent DIDs and pseudo-handles can publish email addresses. | Hashed DID identifiers; no address in public handles or profiles. |
| B7 | The message map is the only link between RFC 5322 IDs and Atmail IDs. It is bridge-local and lost if the bridge changes. | Store the RFC `Message-ID` in origin data, so any bridge can rebuild the map from the user's retained mail. |
| B8 | Model B needs one PDS account per correspondent. PDS software and policies may limit this. | Confirm with the chosen PDS, or run a dedicated PDS. |
| B9 | After the bridge replies `250`, a failed Atmail send needs a bounce, which risks backscatter. | Durable queue, retries with resume, and DMARC-aligned bounces only. |
| B10 | A writer in a bridge mailbox may not be a bridged user. Mailboxes allow public writes (C9). | Outbound relays only for registered DIDs. Others get a bounce message or nothing (decision D6). |
| B11 | An outbound message can name Atmail users who have no bridge address. Email recipients cannot reply to them. | Omit them from email headers and tell the sender, or list them as display text. |
| B12 | `Reply-To` has no Atmail field. Model B replies go to the `From` correspondent DID. | The bridge routes replies by `Reply-To` from origin data. |
| B13 | A public registration record reveals that a user has email. | Make it optional. |
| B14 | Deliverability needs IP and domain reputation that a new operator does not have. | The bridge's own relay, with the §8.1 controls: warm-up tiers, automatic pause, provider feedback programs, and report processing. |
| B15 | The bridge needs the M4 OAuth session and multi-user handling, and M3 sync. | Schedule after M4. |
| B16 | Spec §13 says SMTP needs a separate profile. The pinned Spaces revision may change. | Write the profile against a released Spaces API. |
| B17 | Legal duties (abuse contact, data protection, retention) depend on the operator's jurisdiction. | Operator decision. Not in this document. |
| B18 | Model B creates a DID per external address. Forged `From` addresses can create DIDs without limit. | Create a DID only after DMARC alignment and abuse checks; cap new DIDs per recipient and per domain; remove unused `did:web` identifiers. [0007](0007-spam-audit.md) S17, S18. |

## 15 Decisions

| # | Decision | Selected | Rejected |
| --- | --- | --- | --- |
| D1 | Identity model | B: one hashed DID per external correspondent (§5.2). | A: one bridge DID and extension fields. |
| D2 | Default bridge address | Chosen alias, `alice@bridge.example`. Custom domains as an option. | Handle-derived; custom domain only. |
| D3 | Operator model | Self-hosted first. The design assumes no central operator. | One shared bridge; one per PDS operator. |
| D4 | HTML handling | Text only in the first release. | A sanitized HTML body type. |
| D5 | Oversize mail | Reject during the SMTP transaction. | Deliver without the excess parts. |
| D6 | Unregistered writers in bridge mailboxes | Ignore, and log the DID. | Reply with a notice. |
| D7 | Code location | This repo, as `cmd/atmail-bridge`. | A separate repo. |

With model B, the extension Lexicons `network.atmail.smtp.recipients` and
`network.atmail.smtp.bcc` in §13 are not needed. Gaps B6 and B8 apply.

## 16 Phases

| Phase | Content | Exit check |
| --- | --- | --- |
| P0 | The SMTP profile draft with `network.atmail.smtp.origin` and the optional registration record. | Profile and Lexicons reviewed. |
| P1 | Inbound only: registration, the address directory, MX, authentication checks, conversion, delivery. | An email sent to a test MX appears in an Atmail inbox with origin data. |
| P2 | Outbound: mailbox sync, MIME build, DKIM, queue, bounces, warm-up tiers, provider feedback programs. | A reply from Atmail arrives at an external mailbox with valid DKIM and correct threading headers. |
| P3 | Threading both ways through the message map and origin data. | A multi-message thread keeps its order on both sides. |
| P4 | Custom domains. | A verified custom domain sends and receives with aligned DMARC. A removed DMARC record stops its sending at the next check. |
| P5 | Abuse hardening and operator tooling. | Rate limits, warm-up tiers, automatic pause, suppression, report processing, and suspension under test. |

P1 depends on M3 (sync) and M4 (sessions). The e2e network can add an SMTP
sink container and a test MX for P1 and P2. Deliverability to real providers is
outside CI.

## 17 Prior art

A search found no established atproto to SMTP gateway. These are relevant:

- [Nostr Mail Bridge](https://nogringo.github.io/nostr-mail/bridge): a two-way
  email bridge for Nostr, with an inbound service.
- [orly SMTP bridge package](https://pkg.go.dev/git.smesh.lol/orly/pkg/bridge/smtp):
  a Go SMTP bridge with a DKIM signer and an inbound server.

Review each before P1. This list records search results, not a review.
