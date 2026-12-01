# 0007: Spam and abuse audit

Status: audit complete. Controls are not built. Date: 2026-11-30.
Related: [spec](../specs/README.md) §3, §4, §5, §9; [0001](0001-go-server-design.md) §11;
[0005](0005-m3-plan.md); [0006](0006-smtp-bridge-scope.md).

## 1 Purpose

This audit lists the ways an attacker can send unwanted mail through Atmail, and
through the SMTP bridge in 0006. For each vector it records the current state in
the spec, the TypeScript SDK, and the Go code, and the control to add. It
covers spam, bulk abuse, and phishing. It does not cover attacks on the PDS
itself.

## 2 Method

Sources examined:

- The spec: §3 discovery, §4 spaces, §5 data model and limits, §9 abuse
  controls.
- Upstream Lexicons at the pinned Spaces revision:
  `com.atproto.memberspace.policy`, `memberspace.defs#member`,
  `memberspace.putMembers`, `space.removeWriter`.
- The SDK: `sdks/ts/src/mailbox-sync.ts`, `internal/spaces/adapter.ts`.
- The Go code: `atmail`, `atmail/internal/identity`, `atmail/internal/spaces`.
- The bridge scope in 0006.

Each finding states its evidence. "None" means the source has no control.

## 3 Facts that set the attack surface

| # | Fact | Evidence |
| --- | --- | --- |
| F1 | Mailboxes use `publicWrite: true`. Any account's writes enter the writer set. | Spec §4; `memberspace.policy` `publicWrite` |
| F2 | The mailbox authority can deny a DID: a member entry with `write: false`. | `memberspace.policy` ("except members without write access"), `memberspace.defs#member` |
| F3 | The authority can switch to an allow list: `publicWrite: false` and members with `write: true`. Strangers then cannot write. | `memberspace.policy` |
| F4 | `removeWriter` is temporary. The account returns with its next write. | `space.removeWriter` description |
| F5 | `putMembers` takes at most 100 members per call. The Lexicons state no maximum list size. | `memberspace.putMembers` |
| F6 | The declaration is a public record. It names the mailbox. Public records appear in the public event stream. | Spec §3.1 |
| F7 | A new DID costs the attacker little. A self-hosted PDS can create accounts without limit. A `did:web` needs only a hostname. | atproto identity model |
| F8 | A send reaches at most 100 recipients. There is no per-sender limit across sends. | Spec §5.5 |
| F9 | Import must retain every blob before it completes: up to 25 MiB per delivery. | Spec §5.2, §5.5 |
| F10 | Forwarded context is checked by CID only. It does not prove the original author. | Spec §5.2 |
| F11 | Receivers must support blocking, per-account and per-host rate limits, size limits, and bounded fetch concurrency. Unknown senders may get the `screen` label. | Spec §9 |
| F12 | The SDK sync imports every valid delivery from every writer. It has no blocking, screening, rate limit, or writer cap. | `mailbox-sync.ts` (no such code); its only per-delivery outcome is reject on validation failure |
| F13 | The Go `Receive` and identity resolver have no admission checks. The identity and declaration caches never evict. | `atmail/client.go` `Receive`; `atmail/internal/identity/identity.go` maps without eviction |

F11 is a requirement that neither implementation meets yet (F12, F13). Design
gap G6 already records it for Go.

## 4 Threat model

| Attacker | Capability | Cost |
| --- | --- | --- |
| Bulk sender | Many DIDs on a self-hosted PDS. Writes deliveries to every declared mailbox. | Very low (F7). |
| Targeted phisher | One or few DIDs with lookalike handles. Forged context. | Low. |
| Resource attacker | Large attachments, many writers, many small deliveries. Aims to exhaust storage, bandwidth, or sync time. | Low for the attacker; high for the recipient (§5.3). |
| Email spammer (bridge) | Sends SMTP mail to bridge addresses. Forges `From`. | Very low. |
| Abuser of the bridge | Registers Atmail accounts to send email through a bridge. | Low per account (F7). |
| Compromised account | Sends as a real user, through `atmaild` or a bridge. | Depends on the theft. |

## 5 Vectors

Severity: High means an attacker can flood or harm many users at low cost.
Medium means harm to one user or a costly flood. Low means nuisance only.

### 5.1 Native Atmail

| # | Vector | Severity | Spec | SDK | Go | Control | Owner |
| --- | --- | --- | --- | --- | --- | --- | --- |
| S1 | Address harvesting. Declarations are public (F6), so a bulk sender lists every mailbox. | High | Accepted by design | n/a | n/a | No protocol fix without private discovery. Rely on admission (S2 to S5). | Spec, future |
| S2 | Bulk mail from new DIDs. Public writes (F1) plus cheap DIDs (F7). Blocking one DID (F2) does not stop the next. | High | §9 requires controls | None (F12) | None (F13) | Screen before import: deliveries from unknown writers stay unimported, in a screened list, until the user accepts the sender. Rate limits per writer DID and per writer PDS host. | M3 |
| S3 | Sybil hosts. One PDS host runs many DIDs. | High | §9 per-host limits | None | None | Rate limit and reputation per PDS host, from the writer's DID document. | M3 |
| S4 | Contacts-only mail is possible (F3) but not offered. | Medium | Not mentioned | None | None | An option to set `publicWrite: false` with contacts as members. Strangers then cannot reach the user at all. | M5 |
| S5 | Block lists grow large. Denying each spam DID (F2) adds a member entry; the size bound is unknown (F5). | Medium | Not mentioned | None | None | Keep the block list local to the receiver for screened DIDs. Add Spaces denials only for persistent abusers. Measure the PDS member-list limit. | M3, upstream |
| S6 | Writer-set pollution. Every spam DID stays in `listWriters` (F1, F4), so each sync pass costs one request per writer. | High | Not mentioned | Unbounded | Not built | Sync caps writers per pass. Known senders first, then screened writers in a bounded budget. Denied DIDs are skipped. | M3 |
| S7 | Storage amplification. One delivery with 25 MiB of blobs costs the sender one upload, but each recipient fetches and stores 25 MiB (F9). | High | §5.5 bounds per delivery only | Imports all | Imports all | Screened deliveries do not fetch blobs. Per-sender daily byte budget. Lower advertised `maxTotalAttachmentBytes`. | M3 |
| S8 | Fetch exhaustion. Many deliveries trigger many blob fetches at once. | Medium | §9 bounded concurrency | None | None (design §11 plans a semaphore) | Process-wide blob fetch semaphore and per-host concurrency. | M3 |
| S9 | Cache exhaustion. Each new sender DID adds an identity cache entry that never leaves (F13). | Medium | n/a | n/a | Unbounded maps | Bounded LRU caches with TTL. | M3 |
| S10 | Recipient fan-out. 100 recipients per send (F8), repeated by a compromised `atmaild` account. | Medium | No per-sender limit | None | None | `atmaild` per-account send limits: messages per hour, recipients per day, new-recipient ratio. | M3 (atmaild) |
| S11 | Forged context (F10). A phisher attaches a fake "earlier message from your bank" as context. | Medium | §5.2 says CID proves content only | Displays it | Not built | Display context as "forwarded by <sender>", never as stored mail. Match ancestors against the user's own retained copies first, as the demo history does. | M3 |
| S12 | Lookalike senders. The sender is a DID; clients display handles. Homoglyph or confusable handles imitate real people. | Medium | Not mentioned | None | None | Show the verified handle and flag non-ASCII or confusable characters. Mark first-time senders. | M3 (UI), M5 |
| S13 | Dangerous content. Links, executable attachments, Unicode direction marks in subjects and filenames. | Medium | §9 disables raw HTML and execution | Partial (Markdown only) | Validates structure only | Display link targets. Strip bidirectional control characters in display. Never open attachments automatically. | Clients |
| S14 | Notification wake-ups (M4). Each spam write can trigger a sync notification, and a sync pass. | Low | n/a | n/a | Not built | Coalesce notifications; rate limit syncs per mailbox. | M4 |
| S15 | Reply-all amplification. A spam message with 100 visible recipients invites replies to all. | Low | n/a | n/a | n/a | Warn when replying to all on screened mail. | Clients |

### 5.2 SMTP bridge (0006, model B)

| # | Vector | Severity | Control | Owner |
| --- | --- | --- | --- | --- |
| S16 | Inbound email spam into Atmail. Email spam volume is large and senders forge `From`. | High | Reject before `250`: SPF, DKIM, DMARC, reputation, rate limits. Inbound email also enters the S2 screen. | Bridge P1 |
| S17 | Correspondent DID explosion. Model B creates one DID per external address. Forged random `From` addresses create DIDs without limit. | High | Create a correspondent DID only for mail that passes DMARC alignment and abuse checks. Cap new DIDs per recipient and per sending domain per day. Use deletable `did:web` identifiers under the bridge domain, and remove unused ones. | Bridge P1 |
| S18 | Forged `From` with a valid DID. A spoofed address that passes no DMARC still gets a DID and a display name. | High | No correspondent DID without DMARC pass or aligned SPF or DKIM. Otherwise reject, or deliver as the bridge postmaster DID with "unverified sender" origin data. | Bridge P1 |
| S19 | Outbound spam through the bridge. Atmail accounts (F7) register and send email. The bridge domain then appears on block lists, which harms every user. | High | Registration needs an established account: age, a verified handle, or operator approval. New users start in warm-up tiers. Automatic pause on bounce and complaint rates. Complaint feedback loops. Suspension. [0006](0006-smtp-bridge-scope.md) §8.1. | Bridge P2 |
| S20 | Open relay. A writer that is not registered asks the bridge to send. | High | D6: relay only for registered DIDs. Ignore others. | Bridge P2 |
| S21 | Backscatter. Bounces to forged senders after acceptance. | Medium | Reject during SMTP. Bounce only to DMARC-aligned senders. | Bridge P1 |
| S22 | Address enumeration. SMTP replies or pseudo-handle lookups confirm which addresses exist. | Medium | Same SMTP reply for unknown and unregistered addresses where policy allows. Lookups only for authenticated users (0006 §6.2). | Bridge P1 |
| S23 | Joe jobs. Spammers forge a bridge address as `From` elsewhere, and bounces flood the bridge. | Medium | Publish SPF, DKIM, and a DMARC reject policy for the bridge domain. Drop bounces for messages the bridge did not send, using the message map. | Bridge P2 |
| S24 | Loops. Auto-replies between the bridge and another system. | Low | RFC 3834: never reply to `Auto-Submitted` mail; add loop headers. | Bridge P2 |
| S25 | Mailing-list floods. A user subscribes a bridge address to a high-volume list. | Low | Per-recipient inbound rate limit. Respect `List-Unsubscribe`. | Bridge P5 |

## 6 Findings

1. **Admission is the missing layer.** The spec requires blocking, rate limits,
   and bounded fetching (F11). Neither implementation has them (F12, F13).
   Public writes and cheap DIDs (F1, F7) make every mailbox reachable at no cost.
2. **Import cost falls on the recipient.** One upload by the sender can cost every
   recipient 25 MiB of fetch and storage (S7). Screening must happen before
   blob fetches, not after import.
3. **Blocking by DID does not scale.** Spaces denials are per DID (F2), new DIDs
   are free (F7), and the list size is unknown (F5). Defense must use host
   reputation, first-contact screening, and optional allow lists.
4. **The bridge doubles the surface.** Model B (D1) creates DIDs on demand. Its
   inbound path must reject unauthenticated email before any DID exists (S17,
   S18).
5. **Harvesting is unsolved.** Public declarations (S1) let anyone list every
   mailbox. Admission controls limit the harm; they do not stop the listing.

## 7 Required controls

These change existing plans.

| Control | Vectors | Plan change |
| --- | --- | --- |
| Screen before import | S2, S7, S11, S16 | M3 (0005): `SyncMailbox` takes an admission policy. Deliveries from unknown writers are recorded as screened, without blob fetches or store writes. Accepting a sender imports its screened deliveries. |
| Admission policy | S2, S3, S6, S10 | M3: a `Policy` in the library: block list, allow list, per-writer and per-host rate limits, writer budget per sync pass. `atmaild` stores it per account. |
| Bounded resources | S8, S9 | M3: a blob fetch semaphore; LRU caches in `identity`. |
| Send limits | S10, S19 | M3: `atmaild` per-account limits. Bridge P2: stricter limits for email. |
| Context display | S11 | M3: history marks context as forwarded, with the forwarding sender. |
| Contacts-only option | S4 | M5: the setting and its member-list sync. |
| Bridge admission | S16 to S18 | 0006 P1: authentication before DID creation. |
| Bridge reputation | S19, S23 | 0006 P2: registration gating, send limits, DMARC for the bridge domain. |

## 8 Open questions

| # | Question | Needed for |
| --- | --- | --- |
| Q1 | What member-list size does the pinned PDS allow, and what does it cost per write? | S5 |
| Q2 | Does a denial (F2) remove an existing writer-set entry, or only stop new tracking? | S6 |
| Q3 | Can a receiver read a delivery's attachment sizes without fetching blobs? The envelope lists sizes, so yes, if the record is fetched first. Confirm the read order in sync. | S7 |
| Q4 | Can atproto labelers supply sender reputation (for example a spam label on a DID or PDS host)? | S2, S3 |
| Q5 | Does screening without import conflict with any spec retention rule? Spec §9 lets unknown senders get the `screen` label on imported mail; it does not require import. | S2 |

## 9 Effect on gap tables

- Design gap G6 (no blocking or rate limits) stays open. Section 7 defines its
  scope and assigns it to M3.
- New design gaps: G24, unbounded identity caches (S9); G25, no screen before
  import (S2, S7).
- New bridge gap B18: correspondent DID explosion (S17).
