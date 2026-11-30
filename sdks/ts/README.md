# Atmail TypeScript SDK

Use `AtmailClient` to send mail, sync your mailbox, and edit private mail,
drafts, and labels. Requires Node.js 22.13+ and ESM.

```ts
import { AtmailClient } from '@atmail/sdk'

const client = new AtmailClient({
  session, // OAuthSession, or an authenticated agent.sessionManager.
  mailbox: 'at:space/did:example:alice/network.atmail.mailbox/self',
  store: 'at:space/did:example:alice/network.atmail.store/self',
})

const sent = await client.send({
  to: ['bob.example'], // Handles or DIDs; resolved and pinned before publishing.
  subject: 'Meeting notes',
  text: 'Here are the **notes** from today.',
  attachments: [
    {
      name: 'notes.txt',
      mimeType: 'text/plain',
      bytes: new TextEncoder().encode('Discuss the prototype.'),
    },
  ],
})
```

`send()` resolves recipients, checks their declarations and limits, builds and
publishes each delivery, then saves the outgoing copy. Bcc remains private.
`sent.recordKey` identifies that copy; `sent.status` is `sent`, or `suppressed` if
recovery finds that the copy was already deleted. Publication does not confirm
recipient receipt.

The SDK derives your DID from the session and handles identity resolution, Spaces
credentials, verification, and storage internally. The session retains responsibility
for authentication and token refresh. Both spaces must belong to that session's DID.
No adapter or resolver callbacks are required. See [sessions and network behavior](docs/connection.md).

The pinned Spaces revision supports sending, first import, sync, listings, and
draft/label creation. State changes, draft/label edits or deletion, permanent mail
deletion, and self-mail merges throw `SpacesCasUnavailableError` until upstream
atomic record-CID conditions are available. The action examples below describe the
API; those conditional actions remain gated on this revision.

## Replies and conversation context

```ts
await client.reply(parent.recordKey, {
  to: ['bob.example'],
  cc: ['carol.example'],
  text: 'Adding Carol to the conversation.',
})
```

`reply()` appends the parent to its ordered `ancestors`, preserving the root and
immediate parent within the 32-entry bound. Recipients remain explicit. It defaults
the subject to a reply subject; pass `subject` to override it.

`send()`, `reply()`, and `draft.send()` include available ancestor envelopes by
default, using both independently retained mail and context retained with earlier
mail. Missing ancestors remain references. Context and all its attachment bytes
are retained with the new mail, outside its envelope CID.

A second argument to `send()`/`draft.send()`, or third to `reply()`, controls inclusion:

```ts
await client.reply(
  parent.recordKey,
  {
    to: ['bob.example'],
    cc: ['carol.example'],
    text: 'More detail',
  },
  {
    context: (recipient, envelope) =>
      envelope.contents.sender !== recipient.did,
  },
)
```

Use `context: 'omit'` to send references only, or `'include'` for the default.
A predicate receives a resolved recipient and a candidate envelope. It selects
context separately for each delivery, without changing the shared envelope or
its ancestry. Previous addressing is a heuristic, not a receipt. The checkpoint
freezes context and blob bytes before publication; resumption does not rerun policy.
Limits cover the complete message plus context; the SDK rejects over-limit work
before publishing rather than silently dropping selected history.

`mail.context` returns defensive copies of forwarded ancestor envelopes in ancestry
order. They are supplied by the current sender, not independently authenticated
messages from their claimed authors. They do not appear as separate inbox items,
overwrite original messages, or resurrect deleted mail. A client may match their
CIDs against independently authenticated originals it already has. Ordinary
`send()` and drafts can also specify `ancestors` explicitly; edit a draft with
`ancestors: []` to start a new conversation.

## Read and organize mail

Sync available deliveries, then list retained mail:

```ts
await client.syncMailbox()
const page = await client.listMail({ view: 'inbox', limit: 50 })

for (const mail of page.items) {
  console.log(mail.envelope, mail.state)

  await mail.markRead()
  await mail.archive()
  await mail.trash()
  await mail.restore() // Removes trash; other labels stay unchanged.
}

const existing = await client.getMail(sent.recordKey)
await existing?.setNotes('Follow up next week')
```

`listMail()` reads the private store without syncing. You can show existing mail
immediately, sync in the background, then refresh the list. It defaults to
`view: 'inbox'` and `limit: 50` (maximum 100).

- `view: 'inbox'` or `'outbox'` selects that placement and excludes `archive`,
  `trash`, and `screen`.
- `view: 'all'` includes all retained mail, including those labels.
- `labels: [labelId, ...]` requires every specified label. For example,
  `listMail({ view: 'all', labels: ['archive'] })` opens archived mail.

Each page returns `{ items, cursor? }`. Pass its cursor with the same view and label
filters to continue; an absent cursor means the end. Inbox sorts by local receipt
time, Outbox by first publication time, and All Mail by first retention time, newest
first with descending record keys for ties. Inbox falls back to retention time if
a copy has no receipt provenance. These are live reads: refresh from the first page
to see new arrivals or changed filter membership. Permanently deleted mail is never
listed. An optional `signal` cancels the read.

The SDK discovers writers, pages through their repositories, validates deliveries,
and retains independent copies. Duplicates preserve existing state and skip attachment
downloads; permanently deleted messages stay deleted. Transport cleanup does not
delete retained mail. New arrivals default to unread inbox mail; pass `read` or
`labels` to choose their initial state.

`syncMailbox()` returns counts for `received`, `duplicates`, `alreadyDeleted`,
`rejected` (invalid Atmail records), and `unavailable` (deliveries removed before
fetching). Both methods accept `onRejected({ uri, error })` for diagnostics. Network,
authentication, integrity, and storage errors stop the operation; restart it when
the underlying problem is resolved.

For applications that also want to react to arrivals:

```ts
const controller = new AbortController()

// Watching catches up too; a preceding syncMailbox() is optional.
for await (const mail of client.watchMailbox({ signal: controller.signal })) {
  console.log(mail.envelope)
}
// Call controller.abort() from your shutdown or view cleanup handler.
```

`watchMailbox()` yields newly imported `MailItem` objects, including catch-up
imports. It currently polls every 30 seconds. Set `pollIntervalMs` to adjust polling. Abort ends the watch normally; aborting
`syncMailbox()` rejects it. A write already in flight may still finish. Treat the
stream as UI updates, not a durable event log: retained mail remains authoritative.
Only one sync or watch may run per client instance.

Progress stays in memory by default. Supply `mailboxProgress: { load, save }` to
resume efficiently across restarts; without it, a new client scans and deduplicates
existing deliveries. Use `full: true` to force a fresh scan. See the type-checked
[mailbox example](examples/mailbox.ts) and [connection guide](docs/connection.md#synchronization).

For a specific known delivery URI, `receive(uri)` remains available. It returns
`{ status: 'received' | 'duplicate', mail }` or `{ status: 'alreadyDeleted' }`.

Mail actions include `markRead`, `markUnread`, `archive`, `unarchive`, `trash`,
`restore`, `screen`, `unscreen`, `addLabel`, `removeLabel`, `setNotes`, and `delete`.
`delete()` permanently removes the pair and preserves deletion suppression.
`delete({ scheduled: true })` also requires the observed `trash` label.

Objects hold the version you read. Successful edits update that object's snapshot.
A concurrent edit throws `WriteConflictError`; refresh with `getMail()` and let the
user re-evaluate the action. Automatic mark-read and deletion work should be discarded
on a conflict. The SDK never rebases old edits onto fresh state.

## Drafts and labels

```ts
const draft = await client.drafts.create({ to: ['bob.example'], text: 'Hello' })
await draft.update({ subject: 'A quick question' })
await draft.send()
await draft.delete() // The application decides when to clean up the draft.

const label = await client.labels.create('Projects', '#336699')
await existing?.addLabel(label.id)
await label.rename('Active projects') // Keeps the UUID and memberships.
```

Use `drafts.get(recordKey)` and `labels.get(id)` to reopen saved objects. Draft
updates are partial; unchanged attachments and unknown fields are preserved.
Sending a draft starts a new send and does not claim or delete the draft.
Fixed labels `archive`, `trash`, and `screen` do not need label records.

```ts
const drafts = await client.drafts.list({ limit: 50 })
const labels = await client.labels.list({ limit: 50 })

// Page items have the same actions as objects returned by create() and get().
await drafts.items[0]?.update({ subject: 'Revised draft' })
await labels.items[0]?.rename('Active projects')

if (drafts.cursor) {
  const next = await client.drafts.list({ cursor: drafts.cursor })
  console.log(next.items)
}
```

Both methods read the private store and return `{ items, cursor? }`, without a
mailbox sync or attachment download. They accept `limit` (default 50, maximum 100),
`cursor`, and `signal`. Drafts sort by `updatedAt`, newest first, with descending
UUIDs for ties. Custom labels sort by case-sensitive name, with ascending UUIDs
for ties; fixed labels are not included. Label names use JavaScript string order,
independent of locale.

Keep each cursor with its own store and collection. Pages are live: editing a draft
or renaming a label can move it in the ordering, so refresh from the first page after
changes. See the [listing example](examples/saved-records.ts).

## Interrupted sends

```ts
import { SendError } from '@atmail/sdk'

try {
  await client.send({ to: ['bob.example'], text: 'Hello' })
} catch (error) {
  if (error instanceof SendError) {
    // Resume when the application decides the underlying problem is resolved.
    await client.resumeSend(error.checkpoint)
  } else {
    throw error
  }
}
```

A checkpoint retains the exact message, delivery identities, bytes, and confirmed
publications. Resume skips known publications and never starts a new message.
Saving the outgoing copy can be resumed without publishing again. An uncertain
copy save followed by an absent record stops with `UncertainCopySave`; absence
cannot distinguish a failed write from a saved-then-deleted copy.

For recovery across restarts, configure `saveCheckpoint` on the client. The SDK
awaits it before publishing and at each recovery boundary. Store checkpoints using
structured clone, such as IndexedDB, to preserve `Uint8Array` attachment data.
Without this callback, recovery is available from `SendError.checkpoint` while the
application retains it. Pending work is local application data, not a synchronized
Atmail schema. Give each pending send one active worker.

See the type-checked [send example](examples/send.ts), including restart recovery.

## Lower-level APIs

The existing builders, validators, canonical encoding/CID functions, and store-plan
helpers remain exported for custom integrations. Their public values use JSON AT
encoding (`{$link: string}` for CIDs). Unknown fields remain part of envelope identity.
Only the cleartext envelope profile is implemented; the body union stays open.

## Development

```sh
# Install the ordinary dependencies, then link the pinned, built Spaces workspace.
npm ci --legacy-peer-deps
node scripts/link-spaces.mjs /path/to/built/atproto
npm test          # Lint, formatting, generated-file checks, types, and tests.
npm run lint:fix
npm run format
npm run build
```

ESLint checks TypeScript, examples, tests, and generation scripts. Prettier formats
them consistently, including generated types and schemas. Run `npm run generate`
after changing the authoritative Lexicons; builds detect stale generated files.

The Docker integration build performs this dependency setup automatically; run
`npm run test:e2e` from the repository root. The Spaces, crypto, and identity peer
dependencies come from the pinned upstream workspace.

The package is not published. Build it, then install it from another local project
with `npm install /absolute/path/to/atmail/sdks/ts`, or use `npm pack`.
