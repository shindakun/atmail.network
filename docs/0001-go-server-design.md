# 0001: Go library and server design

Status: draft. Date: 2026-11-30.

## 1 Purpose

The Go implementation of Atmail has two parts:

- `atmail`: a Go library that sends, receives, and stores Atmail for one account.
- `atmaild`: a server that runs the library for many accounts and serves a browser UI.

Both implement the version 1 personal profile in [specs/README.md](../specs/README.md).
The spec is authoritative. Where this design and the spec differ, the spec wins
and this design changes.

| TypeScript part | Path | Go part |
| --- | --- | --- |
| SDK client core | `sdks/ts/src` | `atmail` |
| Lower-level builders, validators, encoding | `sdks/ts/src` | `atmail/encoding`, `atmail/validate`, `atmail/lexicon` |
| Spaces connection and `@atproto/space` | `sdks/ts/src/internal/spaces`, upstream | `atmail/internal/spaces` |
| Demo backend | `examples/webapp/backend.ts`, `server.ts` | `cmd/atmaild`, `internal/server` |

The TypeScript SDK stays maintained. The conformance fixtures keep the two
implementations in agreement. A store written by either implementation is valid
for the other.

## 2 Scope

In scope:

- Send, reply, and resume an interrupted send.
- Import deliveries from the mailbox space into the store space.
- List mail by view, label, and cursor. Read one message with its history.
- Create and list drafts and labels.
- Blocking, rate limits, and bounded fetch concurrency (spec §9).
- `atmaild`: OAuth login for many users, a JSON HTTP API, durable pending sends,
  and durable sync progress.

Out of scope, per spec §1: groups, SMTP, HTML mail, read receipts, recall, E2EE,
and offline edit replay.

Gated until upstream Spaces adds record-CID CAS (spec §10.2): state edits (read,
archive, trash, screen, labels, notes), draft and label edits and deletion,
permanent mail deletion, and self-mail merges. These operations return
`SpacesCasUnavailable`. Nothing emulates CAS.

## 3 Reused assets

| Asset | Use |
| --- | --- |
| `lexicons/network/atmail/*.json` | Embedded with `embed`. Lexicon-layer validation. |
| `conformance/fixtures/cases`, `boundaries.json`, `canonical.json`, `blobs.json`, `discovery.json` | Go table tests read these files in place. |
| `conformance/fixtures/transactions.json`, `lifecycles.json` | Input for the transaction harness. Needs CAS. |
| `e2e/compose.yaml`, `e2e/run.mjs`, gateway, PKI | Three pinned Spaces PDSes. An `atmaild` service joins the private network. |
| `examples/webapp/client.ts`, `index.html`, `styles.css` | Browser UI. `atmaild` serves the built files. |
| `examples/webapp/demo.test.ts` | HTTP tests. `base` points at `atmaild`. |

## 4 Architecture

```text
Browser ──HTTP/JSON──► atmaild ──► atmail.Client (one per account)
                          │            ├──XRPC──► own PDS (OAuth session, DPoP)
                          │            ├──XRPC──► remote PDSes (public and space-credential reads)
                          │            └──HTTPS─► DID documents (did:plc, did:web)
                          └──► SQLite (sessions, pending sends, sync progress, mirrors)
```

`atmaild` holds one `atmail.Client` per account. Each account has one mailbox
space and one store space. Both belong to the account DID.

Per account, `atmaild` runs:

- One sync worker. It polls the mailbox space and imports deliveries.
- Zero or more send workers. Each pending send has exactly one worker.

## 5 Layout

Module path: `github.com/shindakun/atmail.network`. The `go.mod` file is at the
repo root. The `go` directive is 1.27, the minimum indigo requires.

| Path | Visibility | Contents |
| --- | --- | --- |
| `atmail` | Public | `Client`, `Session`, send, reply, resume, sync, watch, list, get, drafts, labels, errors. M2 built send, resume, and receive. M3 built sync, list, get, and reply. |
| `atmail/lexicon` | Public | Embedded Lexicons. Record types for every `network.atmail` document. Lexicon validation. |
| `atmail/encoding` | Public | DRISL-CBOR encode, record CID, blob CID, mail key, encoded size. |
| `atmail/validate` | Public | Atmail rules from spec §5. Diagnostic codes match `conformance/lib/protocol.mjs`. |
| `atmail/internal/identity` | Private | Handle and DID resolution, reverse handle check, PDS endpoint, KEM key, declaration fetch and cache. |
| `atmail/internal/spaces` | Private | The read client: XRPC calls, grants, limits, `listRepoOps` sync. Subpackages `kem`, `mac`, `sig`, `httpsig`, `token`, `lthash`, `repo`, `star`, `lexcbor`, `verify` port `@atproto/space`. |
| `atmail/internal/sf` | Private | RFC 9651 structured fields, as the `structured-headers` npm package parses and serializes them. |
| `internal/safehttp` | Private | The HTTP client for destinations other parties choose: private addresses refused after DNS, no redirects, no proxy. |
| `internal/pwsession` | Private | A password `Session` for tests and the e2e tools. |
| `atmail/internal/tools` | Private | e2e tools: `e2eread` reads a record; `e2email` sends and receives. |
| `atmail/internal/store` | Private | Store plans, retention markers, publication records, listings. |
| `cmd/atmaild` | Binary | Flags, config, HTTP listener, signal handling. |
| `internal/server` | Private | HTTP handlers, JSON types, host and origin checks, job table. |
| `internal/auth` | Private | atproto OAuth client, browser login, session encryption. |
| `internal/db` | Private | SQLite access and the migration runner. |
| `internal/conformance`, `internal/testpki` | Private | Test support: fixture loading, a throwaway CA for TLS tests. |
| `migrations` | | Numbered SQL files and their `embed.go`. |
| `docs` | | Numbered design docs. |

### 5.1 Library surface

```go
type Session interface {
	DID() syntax.DID
	// Do sends an authenticated request to the account's own PDS.
	// The path always starts with /xrpc/.
	Do(req *http.Request) (*http.Response, error)
}

type Config struct {
	Session         Session
	Mailbox         syntax.SpaceRef
	Store           syntax.SpaceRef
	Checkpoints     CheckpointStore // optional; memory when nil
	MailboxProgress ProgressStore   // optional; memory when nil
	Mirrors         MirrorStore     // optional; memory when nil
	Network         NetworkConfig
	Policy          ImportPolicy    // block list, rate limits, initial read and labels
}

func New(cfg Config) (*Client, error)
```

`CheckpointStore`, `ProgressStore`, and `MirrorStore` match the TS hooks
`saveCheckpoint` and `mailboxProgress`. `MirrorStore` has no TS hook: it keeps the
verified commit and digest across restarts (gap G8). `atmaild` implements all
three with SQLite.

## 6 Dependencies

| Dependency | Use |
| --- | --- |
| Go stdlib | `net/http`, `crypto/hpke`, `crypto/ecdh`, `crypto/ecdsa`, `crypto/hmac`, `crypto/sha256`, `crypto/aes`, `crypto/cipher`, `encoding/json`, `log/slog`, `database/sql`, `embed`. |
| `github.com/bluesky-social/indigo` | `atproto/syntax` (DIDs, NSIDs, space URIs, space refs), `atproto/atdata` (CBOR, CID links, blobs), `atproto/identity` (DID resolution), `atproto/atcrypto` (P-256 and secp256k1 keys), `atproto/auth/oauth`, `api/atproto` (generated `com.atproto.space.*` and `memberspace.*` types). |
| `lukechampine.com/blake3` | LtHash element expansion. indigo already depends on it. |
| `github.com/glebarez/go-sqlite` | `atmaild` database, through `database/sql`. Pure Go over `modernc.org/sqlite`. The library does not import it. |

The pinned Spaces revision is `355b73380411a24c751b9896ee9e17f5b593bca7`
(`e2e/upstream.json`). indigo carries the same 30 `com.atproto.space` Lexicon files.
indigo has no port of `@atproto/space`. `atmail/internal/spaces` ports it.

### 6.1 Port of `@atproto/space`

The TypeScript package has 15 source files with 2,049 lines, plus 9 test files.
The Go port covers the parts the SDK calls:

| TS module | Function | Go building blocks |
| --- | --- | --- |
| `credential.ts` | Space credential and delegation token parse. Expiry read. | `encoding/json`, `encoding/base64` |
| `http-signature.ts` | RFC 9421 request signatures, `ecdsa-p256-sha256`. `createSpaceSigHeaders`. | `crypto/ecdsa`, a structured-field parser (stdlib has none) |
| `kem.ts` | DHKEM(P-256, HKDF-SHA256), HPKE export-only key schedule. `encapsulate`. | `crypto/hpke` |
| `mac.ts` | Record and commit MAC profiles. `formatMacRequest`, `verifyRecordMac`, `verifyCommitMac`. | `crypto/hmac`, `crypto/sha256` |
| `lthash.ts` | LtHash repo digest with BLAKE3 expansion. | `lukechampine.com/blake3` |
| `repo-commit.ts` | `RepoCommit` digest accumulator, `verifyCommit`. | `atmail/encoding` |
| `sync/consumer.ts` | `verifyRepoStarFull`, op application. | A strict STAR reader (G21) |

Every ported function runs the upstream vectors from `packages/space/src/*.test.ts`
as Go table tests, and the cross-implementation vectors in
`conformance/fixtures/spaces`. M1 built the port; see [0003](0003-m1-plan.md).
indigo `dasl/star` is not used: it is less strict than upstream (G21).

The credential `exp` claim is read without signature verification. It only
schedules renewal. The PDS enforces the credential.

## 7 Wire calls

Own PDS, through the account session:

| Call | Purpose |
| --- | --- |
| `GET com.atproto.identity.resolveHandle` | Handle to DID. Then check `alsoKnownAs`. |
| `GET com.atproto.space.getDelegationToken` | Start a space credential grant. |
| `POST com.atproto.repo.uploadBlob` | Upload attachment bytes. Check the returned CID. |
| `POST com.atproto.space.createRecord` | Publish a delivery into a recipient mailbox. |
| `POST com.atproto.space.applyWrites` | Atomic create-only batches in the own store. |
| `GET com.atproto.space.getRecord` | Read own store records and own deliveries. |

Remote, no session:

| Call | Host | Purpose |
| --- | --- | --- |
| DID document fetch | PLC directory or `did:web` host | PDS endpoint, KEM key. |
| `GET com.atproto.repo.getRecord` | Recipient PDS | Read `network.atmail.declaration/self`. |
| `POST com.atproto.space.authorizeSpaceSync` | Space authority PDS | Exchange the delegation token for a credential bound to a fresh P-256 key. |
| `GET com.atproto.space.listWriters` | Space authority PDS | Enumerate mailbox writers. |
| `GET com.atproto.space.getRepo` | Writer PDS | STAR snapshot. MAC verified. |
| `GET com.atproto.space.listRepoOps` | Writer PDS | Incremental ops. MAC verified. |
| `GET com.atproto.space.getRecord` | Writer PDS | One delivery. MAC verified. |
| `GET com.atproto.space.getBlob` | Writer PDS | Attachment bytes. Size bounded. |

M4 adds the notification receiver: `com.atproto.space.confirmRegistration` and
`com.atproto.space.notifySpaceUpdate` handlers in `atmaild`, and the `notify`
field on `authorizeSpaceSync`.

All writes set `validate: false`. The library validates every record before it
writes it. Remote URLs never go through the session.

## 8 Flows

### 8.1 Send

1. Validate input. Resolve handles. Pin each recipient DID.
2. Fetch each declaration through the 5-minute cache. Select the version.
   Compute effective limits (spec §3.4).
3. Build the envelope. Generate `messageId` and `createdAt`. Compute `envelopeCid`
   and the mail key. Choose context per recipient.
4. Save the checkpoint. It holds the envelope, per-recipient deliveries, blob
   bytes, and delivery keys.
5. For each delivery with no confirmed publication: upload blobs, write the
   attempt record, call `createRecord`, write the confirmation record. Save the
   checkpoint after each step.
6. After all publications are confirmed, set `copySaveAttempted` and save. Then
   commit `mail`, `state`, and the retention marker in one `applyWrites` batch.
7. Mark the send complete.

| Condition | Result |
| --- | --- |
| Attempt record exists, remote delivery absent | `PublicationUncertain`. Stop. Do not republish. |
| `copySaveAttempted` set, copy absent | `UncertainCopySave`. Stop. Do not recreate. |
| Copy exists with matching CID, recipients, and `sentAt` | Complete. No more writes. |

A deliberate new send uses a new `messageId`.

### 8.2 Sync and import

1. Page `listWriters` from the saved cursor. Enumerate all writers when no cursor
   exists, when the last sync is 72 hours old or older, or when `full` is set.
2. For each writer, call `listRepoOps` from the saved revision. On
   `RepoHistoryUnavailable`, call `getRepo` and verify the full snapshot.
3. For each `network.atmail.delivery` op with a CID, fetch the record and verify it.
4. Skip deliveries from blocked DIDs. Apply the per-sender and per-host rate limits.
5. Validate per spec §5 and the receiver limits. A record that fails, including
   `DeliveryCidMismatch` and `DeliveryUriMismatch`, counts as rejected. Log it and
   continue with the next record.
6. Fetch every blob in the envelope and context under the global fetch semaphore.
   Check size and CID.
7. Upload blobs to the own PDS. Commit `mail`, `state`, and the retention marker in
   one create-only batch.
8. Save progress after each writer. Save the space cursor at the end of the pass.

Import deduplicates on `(sender DID, message ID, recipient DID)` through the mail
key. A retention marker without its mail pair is `InconsistentStore`.

### 8.3 Listing and history

Listings read a verified store snapshot, then filter and sort locally with
keyset cursors.

| View | Sort key, newest first | Tie break |
| --- | --- | --- |
| `inbox` | `received.receivedAt`, else `storedAt` | Record key, descending |
| `outbox` | `sentAt` | Record key, descending |
| `all` | `storedAt` | Record key, descending |

History resolves each ancestor reference in this order: the own retained copy
with an exact CID match, then a context envelope with a matching CID, then
"missing". History never reads another account's store.

## 9 Persistence

### 9.1 PDS store

Synchronized Atmail data lives in the store space. The store also holds three
private bookkeeping collections that the TS SDK writes. The Go library uses the
same names, keys, and fields.

| Collection | Key | Fields |
| --- | --- | --- |
| `network.atmail.adapter.retention` | Mail key | `version: 1`, `sender`, `messageId`, `recipient`, `status: retained \| deleted` |
| `network.atmail.adapter.publicationAttempt` | CID of `{uri: deliveryUri}` | `version: 1`, `uri`, `cid` |
| `network.atmail.adapter.publication` | Same | `version: 1`, `uri`, `cid`, `confirmedAt` |

Spec §5.11 defines these records. Their Lexicons are in
`lexicons/network/atmail/adapter/`, and the `network.atmail.store` space lists
them as collections.

### 9.2 `atmaild` database

SQLite holds server-local data only.

| Table | Contents | Lifetime |
| --- | --- | --- |
| `accounts` | DID, mailbox ref, store ref, block list, import policy. | Until the account leaves. |
| `oauth_sessions` | Tokens and DPoP keys, encrypted. | Until logout or revocation. |
| `send_checkpoints` | Checkpoint and blob bytes. | Until complete. A failed send with no resume for 7 days is deleted. |
| `send_requests` | Browser request ID, input fingerprint, checkpoint ID, state. | 7 days after the last state change. |
| `mailbox_progress` | Space cursor, last sync time, writer revisions. | Account lifetime. |
| `repo_mirrors` | Verified commit and digest per space and writer. | Account lifetime. |
| `declaration_cache` | Declaration per DID with fetch time. | 5 minutes (spec §3.2). |

Migrations are numbered SQL files in the root `migrations` directory. `atmaild` applies
them forward only at startup.

Deleting an expired checkpoint ends that send. The user starts a new send with a
new `messageId`. Deletion never triggers publication.

### 9.3 Trust model

The operator of an `atmaild` instance holds OAuth sessions for its users. It
reads their plaintext mail, Bcc lists, drafts, and labels. Users must trust the
operator with all of it. Spec §9 states that this profile does not hide plaintext
from hosts. `atmaild` is a host in that sense.

- OAuth tokens and DPoP private keys are encrypted with AES-256-GCM. The key
  comes from a file named in config. It is never stored in the database.
- The database holds no mail content except send checkpoints.
- Logs carry DIDs, record keys, and diagnostic codes. Logs never carry subjects,
  bodies, filenames, Bcc recipients, or tokens.
- A user's API calls reach only that user's account.

## 10 HTTP API

Version 0 matches the demo API, so the existing UI and `demo.test.ts` run
unchanged. `{account}` is the account's configured ID, as the demo uses
(`alice`). See [0005](0005-m3-plan.md) §4.

| Method and path | Request | Response |
| --- | --- | --- |
| `GET /health` | | `{ready}` |
| `GET /api/bootstrap` | | `{instance, ready, accounts}` |
| `GET /api/accounts/{account}/mail?view&cursor` | | `{items, cursor?}`, 50 per page |
| `POST /api/accounts/{account}/sync` | `{}` | `{syncedAt}` |
| `POST /api/accounts/{account}/send` | `{id, to, subject, text, replyTo?}` | 202 `{id, state, recordKey?, error?}` |
| `GET /api/accounts/{account}/sends/{id}` | | `{id, state, recordKey?, error?}` |
| `POST /api/accounts/{account}/sends/{id}/resume` | `{}` | 202 `{id, state, recordKey?, error?}` |

Rules:

- POST bodies are `application/json`, 128 KiB maximum.
- Every response sets `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`,
  `Referrer-Policy: no-referrer`, and a strict CSP.
- Errors are `{error}`. Upstream failures return 502.
- The Host header must match the configured origin. POST requests need a matching
  `Origin` header.
- A send ID is a lowercase UUIDv4. The same ID with the same input returns the
  existing job. The same ID with different input returns 409.

M4 adds login (`/auth/login`, `/auth/callback`, `/auth/logout`) and a session
cookie. `/api/bootstrap` then lists only the signed-in user's accounts.

Version 1 adds drafts, labels, attachments, single-message reads, and the gated
state actions. The gated actions return 501 with `SpacesCasUnavailable` until
CAS lands.

## 11 Limits

Protocol limits come from spec §5.5 and §5.9. The library also enforces these
operational limits, taken from the TS SDK:

| Limit | Value |
| --- | --- |
| HTTP request timeout to PDSes | 15 s |
| JSON response body | 8 MiB |
| STAR snapshot | 32 MiB |
| Blob read | Declared size |
| `listRepoOps` pages per pass | 1,000 |
| Ops per pass | 100,000 |
| Writer re-enumeration window | 72 hours |
| Default poll interval | 30 s |
| Credential reuse margin | 10 s before `exp` |
| Redirects | None followed |

Spec §9 controls:

| Control | Implementation |
| --- | --- |
| Blocking | Per-account DID block list. Import skips blocked senders. |
| Rate limits | Token bucket per sender DID and per sender PDS host, per account. |
| Fetch concurrency | Process-wide semaphore on blob fetches. |

## 12 Errors

Diagnostic codes match the TS SDK and `conformance/lib/protocol.mjs`. The API
maps them to HTTP status:

| Class | Codes | Status |
| --- | --- | --- |
| Input | Validation codes, `HandleMismatch`, `UnsupportedVersion` | 400 |
| Conflict | `WriteConflict`, `PublicationInProgress` | 409 |
| Gated | `SpacesCasUnavailable` | 501 |
| Stopped send | `PublicationUncertain`, `UncertainCopySave` | 200, job `state: failed` with the code |
| Upstream | `RpcError`, `ResponseLimit`, `RepoHistoryUnavailable` | 502 |

## 13 Testing

| Layer | Test | Runs in |
| --- | --- | --- |
| Encoding | `canonical.json` hex, CIDs, mail keys. | `go test` |
| Validation | All 149 `cases/*.json`, `boundaries.json`, `blobs.json`, `discovery.json`. Codes must match. | `go test` |
| Spaces crypto | Upstream `@atproto/space` test vectors. | `go test` |
| Library core | Memory store fake. Send, import, sync, history, uncertain outcomes. | `go test -race` |
| Network | `atmaild` container on the e2e network. `demo.test.ts` against its API. | `npm run test:e2e` |
| Interop | TS sends, Go imports. Go sends, TS imports. Each reads the other's store. | `npm run test:e2e` |
| Transactions and lifecycles | `transactions.json` (17 scenarios), `lifecycles.json` (27 scenarios). | After upstream CAS |

The Go tests and the Node runner must agree on every fixture. A disagreement is
a bug in one of them or in the spec.

## 14 Milestones

| Milestone | Content | Exit check |
| --- | --- | --- |
| M0 | `atmail/encoding`, `atmail/lexicon`, `atmail/validate`. Adapter Lexicons and spec section. | All value fixtures pass in Go and Node. |
| M1 | `atmail/internal/spaces`, `atmail/internal/identity`, `internal/safehttp`. | Upstream vectors pass. Read a delivery from the e2e PDSes. |
| M2 | Send and import in `atmail`. | Go sends A to B and B imports, across split PDSes. TS and Go interop. |
| M3 | Sync, listings, history. `atmaild` with SQLite and API v0. Polling. | `demo.test.ts` passes against `atmaild`. |
| M4 | OAuth login, many users, session encryption, notification receiver, rate limits. Plan: [0008](0008-m4-plan.md). | OAuth login against the live test PDS and bsky.social, with mail on the live test PDS. A notification triggers sync. |
| M5 | Drafts, labels, and attachments in the API and UI. | Create and list through the UI. |
| M6 | CAS-gated actions and the transaction harness. | `transactions.json` and `lifecycles.json` pass. Blocked on upstream. |

M0 is built ([0002](0002-m0-plan.md)). M1 is built ([0003](0003-m1-plan.md)). M2 is built ([0004](0004-m2-plan.md)). M3 is built, with open items ([0005](0005-m3-plan.md) §7).

## 15 Gaps

| # | Gap | Where | Resolution |
| --- | --- | --- | --- |
| G1 | Upstream `applyWrites` has no record-CID CAS. Edits, deletion, and self-mail merges are blocked. | spec §10.2, §13.2 | Gated. M6. |
| G2 | The SDK wrote three `network.atmail.adapter.*` collections with no Lexicon and no spec section. | `docs/internals.md`, spec §10.2 | Closed. Spec §5.11 and `lexicons/network/atmail/adapter/`. |
| G3 | `deleted` retention markers are read but never written. Deletion suppression (spec §7) does not exist yet. | `adapter.ts` | Needs CAS. M6. |
| G4 | No declaration cache. Spec §3.2 recommends 5 minutes. | `discovery.ts:44` | Closed in M1. `identity.Resolver` caches results for 5 minutes and never caches failures. |
| G5 | No notification receiver. Spec §6 says to use Spaces notifications. | `mailbox-sync.ts` | Polling built in M3. Receiver in M4. |
| G6 | No blocking or rate limits. Spec §9 requires both. | TS SDK | M3 built blocking, screening, and a writer budget per pass. Rate limits remain open as G26. Scope in [0007](0007-spam-audit.md) §7. |
| G7 | `DeliveryCidMismatch` and `DeliveryUriMismatch` stop the whole sync pass. | `mailbox-sync.ts:545-549` | Go rejects the record and continues. |
| G8 | The verification mirror is in memory. Every restart forces a full `getRepo` of every writer. | `network.ts` | `MirrorStore` in SQLite. |
| G9 | The credential `exp` is read without signature verification. | `network.ts` | Same in Go: `token.ParseCredential` (M1). The PDS enforces the credential. |
| G10 | `copySave` state `confirmed-uncommitted` exists in the type but nothing sets it. | `store.ts:64` | Not ported. |
| G11 | The 72-hour window, 8 MiB and 32 MiB caps, 15 s timeout, and pagination caps are SDK policy, not spec. | TS SDK | Go uses the same values. Closed in M3. The read client enforces the caps and timeout; sync enforces the 72-hour window. |
| G12 | No runner for `transactions.json` and `lifecycles.json`. Spec §13.1 asks for one. | `scripts/check.mjs` | M6. |
| G13 | The demo has no user authentication, keeps credentials and jobs in memory, and caps jobs at 1,000 per account. | `examples/webapp` | M3: `atmaild` keeps jobs and checkpoints in SQLite and keeps the 1,000-job cap. M4: authentication. |
| G14 | The root README example calls `markRead`, `archive`, `trash`, and `restore`. These throw on the pinned revision. | `README.md` | Separate change. |
| G15 | The demo send ID check is `^[0-9a-f-]{36}$`, not UUIDv4. | `backend.ts` | Separate change. Go checks UUIDv4. |
| G16 | OAuth, DPoP, public identity providers, and notification callbacks have no tests. | `capabilities.json` | M4 exit check. |
| G17 | Everything targets one unreleased Spaces revision in PDS dev mode. The Spaces API can change. | `e2e/upstream.json` | Pin indigo to a commit with matching Lexicons. |
| G18 | A multi-user server reads every user's plaintext mail and Bcc lists. | spec §9 | Trust model in §9.3. |
| G19 | Each pending send holds up to 25 MiB of attachment bytes (aggregate limit, spec §5.5). | spec §5.7 | 7-day expiry for failed sends. |
| G20 | indigo `syntax.ParseATURI` rejects `at:space/...` record URIs. The Lexicon `at-uri` format on `received.deliveryUri` fails in indigo's validator. | indigo `atproto/lexicon` | Closed in M0. `atmail/lexicon` checks the field as a full Spaces record URI. See [0002](0002-m0-plan.md). |
| G21 | indigo `dasl/star` does not reject non-minimal varints or non-canonical meta. Upstream STAR does. | indigo `dasl/star` | Closed in M1. `atmail/internal/spaces/star`. See [0003](0003-m1-plan.md). |
| G22 | indigo `atdata.UnmarshalCBOR` rejects record values that upstream accepts: floats, and other forms strict `cborg` allows. A repo host hashes raw bytes, so a reader built on it would refuse valid repos. | indigo `atproto/atdata` | Closed in M1. `atmail/internal/spaces/lexcbor` checks values by upstream's rules; `star.json` holds 26 cases. |
| G23 | indigo `Identity.PDSEndpoint` checks neither the service type nor the URL scheme. The SDK requires `AtprotoPersonalDataServer` and `https`. | indigo `atproto/identity` | Closed in M1. `identity.Identity.PDS` checks both. |
| G24 | The identity and declaration caches never evict. Many sender DIDs grow memory without bound. | `atmail/internal/identity` | Closed in M3. LRU caches bounded at 10,000 entries each. [0007](0007-spam-audit.md) S9. |
| G25 | Sync imports every valid delivery from every writer, with blob fetches. Spam costs each recipient storage and bandwidth. | TS SDK `mailbox-sync.ts`, Go plan | Closed in M3. Unknown writers are screened before any repo request. [0007](0007-spam-audit.md) S2, S7. |
| G26 | No rate limits per writer, per host, or per account send. A writer under the budget can still deliver without limit, and an account can send without a time limit. | Go M3 | M4. Values in [0008](0008-m4-plan.md) D7. [0007](0007-spam-audit.md) §7 (admission policy, send limits), S10. |
| G27 | The session key has no rotation. A leaked key file exposes every session. | `atmaild` | M4 adds a key ID byte to each sealed value. The re-seal command comes after M4. [0008](0008-m4-plan.md) D8. |
| G28 | Localhost mode has no notifications. A PDS cannot reach localhost. | `atmaild` | Polling covers it. Production mode needs a public HTTPS origin. |
| G29 | indigo `AuthRequestData` drops the PAR `expires_in`. | indigo `atproto/auth/oauth` | A fixed 10-minute auth request lifetime. [0008](0008-m4-plan.md) D6. |
| G30 | `_lexicon.atmail.network` is not published. No live PDS grants the Atmail space scopes, so OAuth sign-in fails outside test networks. | DNS, NSID authority | The domain owner publishes with `atmaild lexicons publish`. [0009](0009-lexicon-publication.md). |

## 16 Decisions

| # | Decision |
| --- | --- |
| D1 | One operator runs `atmaild` for many users. |
| D2 | Go ships a public library (`atmail`) and a server (`atmaild`). The TS SDK stays maintained. |
| D3 | The public library lives at the module root path `atmail`, beside `cmd/atmaild` and `internal/`. |
| D4 | `atmaild` uses SQLite through `github.com/glebarez/go-sqlite`, a cgo-free driver. |
| D5 | Sync polls in M3. The notification receiver ships in M4. |
| D6 | The adapter collections keep their SDK names and fields and get Lexicons. |
| D7 | Failed sends with no resume for 7 days are deleted. |
| D8 | API v0 matches the demo JSON API. |
| D9 | Sync rejects a bad delivery record and continues. |
| D10 | OAuth tokens and DPoP keys are encrypted at rest. The operator trust model is documented. |
| D11 | The credential `exp` is read without signature verification. |
