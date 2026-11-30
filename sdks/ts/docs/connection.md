# Sessions and network behavior

`AtmailClient` takes an authenticated AT Protocol session and two existing spaces:

```ts
import { AtmailClient } from '@atmail/sdk'

const mail = new AtmailClient({
  session, // OAuthSession, or agent.sessionManager after login.
  mailbox: 'at:space/did:example:alice/network.atmail.mailbox/self',
  store: 'at:space/did:example:alice/network.atmail.store/self',
})

await mail.send({ to: ['bob.example'], text: 'Hello' })
await mail.syncMailbox()
const inbox = await mail.listMail()
```

The session exposes `did` and `fetchHandler(pathname, init)`, the shape used by
`OAuthSession` and `@atproto/api` session managers. The SDK calls the method on
its original object, preserving its binding. The session owns login, refresh,
OAuth DPoP, and PDS routing; Atmail does not read or store its tokens.

The session must have a DID when constructing the client. Mailbox and store must
belong to that DID. If the session logs out or changes accounts, subsequent network
operations fail with `SessionChanged`; construct a new client for the new session.
An already issued write may still finish when the session changes.

Authenticated requests use only relative `/xrpc/...` paths. Remote DID documents,
declarations, and Spaces reads use a separate connection. The SDK never passes a
remote recipient's absolute URL to the session's authenticated handler.

## Identity and access

The SDK resolves handles through the session's PDS and verifies the DID document's
reverse handle binding. Its built-in resolver supports AT Protocol `did:plc` and
root-hostname `did:web` identities. PDS endpoints and KEM keys come from those
documents. The public Atmail declaration must already be published.

Spaces credentials are obtained through the session, bound to generated device
keys, cached, and renewed before expiry. Revocation/expiry failures invalidate
the cached grant and propagate; retrying the operation reauthorizes.
The SDK verifies record MACs, full repository digests, and incremental continuity.

## Synchronization

`syncMailbox()` discovers and imports available deliveries. `watchMailbox()`
uses polling; notification callback registration is not implemented. Source
cleanup does not delete retained mail. A fresh process or missing incremental
verification state causes a full verified fetch.

Listings currently fetch coherent repository snapshots, then filter and sort
locally with keyset cursors. This favors correctness over indexing large stores.
Optional numeric settings adjust the defaults:

```ts
const mail = new AtmailClient({
  session,
  mailbox,
  store,
  network: { timeoutMs: 15_000, maxSnapshotBytes: 32 * 1024 * 1024 },
})
```

JSON bodies are capped at 8 MiB; attachment reads are bounded by declared size.
Operations with an AbortSignal cancel network reads and waits. No automatic
mutation retry is added. `RpcError` exposes XRPC status, error code and Retry-After;
application policy decides when to retry.

## Recovery and current limits

`saveCheckpoint` and `mailboxProgress` are optional application persistence hooks.
Store checkpoints atomically using structured clone storage to preserve attachment
byte arrays. A fresh `send()` creates a new message; resume interrupted work with
`resumeSend(checkpoint)`.

The private store contains internal retention and publication bookkeeping. Copy it
with mail during backup or portability operations. Confirmed publications survive
source cleanup and are never recreated. After an uncertain attempt, an absent
delivery raises `PublicationUncertain`, since it might have committed and then
been cleaned up. A process crash just before publication can also leave this
conservative outcome.

State changes, draft/label edits and deletion, permanent mail deletion, and
self-mail merges require upstream record-CID CAS. They currently throw
`SpacesCasUnavailableError` before conditional store writes. No separate adapter
can be supplied through the public constructor to bypass this gate.

The connection implementation and memory adapter seam are internal. See
[internals](internals.md) for contributor notes and the
[integration report](../../../e2e/VERIFICATION.md) for tested behavior.
