import type { AtmailAdapter } from '../src/internal/adapter.js'
import type { MailboxSource } from '../src/mailbox-source.js'
import {
  AtmailClient,
  type AtmailClientOptions,
  type AtprotoSession,
  createDraft,
  createLabel,
  finalizeDraft,
  prepareSend,
  parseAtmail,
  planCreate,
  planUpdate,
  planDelete,
  type Store,
  type Envelope,
  type Recipient,
  type Directory,
  type Mail,
  type Label,
  type MailItem,
  type MailboxSyncResult,
  type MailboxProgressStore,
  type MailPage,
  type MailQuery,
  type MailSnapshotPage,
  type DraftPage,
  type LabelPage,
  type RecordListQuery,
  type RecordSnapshotPage,
} from '@atmail/sdk'

async function checkTypes(
  store: Store,
  directory: Directory,
  recipient: Recipient,
) {
  const label = await createLabel('Work', '#123abc')
  const draft = await createDraft({ to: [recipient.did] })
  const message = await finalizeDraft(draft, store.ownerDid)
  const envelope: Envelope = message.envelope
  await prepareSend(message, [recipient])
  const parsed: Label = await parseAtmail('network.atmail.label', label.value, {
    recordKey: label.recordKey,
  })
  await planCreate(store, label.recordKey, parsed)
  const mail = {} as Mail
  // @ts-expect-error Mail requires paired retention and suppression, not generic CRUD.
  await planCreate(store, 'key', mail)
  // @ts-expect-error Mail updates must preserve the immutable envelope.
  await planUpdate(store, { recordKey: 'key', cid: 'cid', value: mail }, mail)
  // @ts-expect-error Mail deletion requires both records and suppression.
  await planDelete(store, { recordKey: 'key', cid: 'cid', value: mail })
  // @ts-expect-error Lexicon string fields do not accept numbers.
  await createDraft({ subject: 42 })
  // @ts-expect-error Directory lookup results are untrusted until validated.
  const declaration: Label = await directory.getDeclaration(store.ownerDid)

  return { envelope, declaration }
}

void checkTypes

async function checkClientTypes(client: AtmailClient) {
  const page: MailPage = await client.listMail({ view: 'inbox', limit: 50 })

  for (const mail of page.items) {
    await mail.markRead()
  }

  await client.listMail({ cursor: page.cursor })
  await client.listMail({ view: 'all', labels: ['archive'] })
  // @ts-expect-error Archive is a label, not a placement view.
  await client.listMail({ view: 'archive' })
  // @ts-expect-error Listing returns a page, not an arrival stream.
  const stream: AsyncIterable<MailItem> = client.listMail()
  void stream
  const synced: MailboxSyncResult = await client.syncMailbox({
    labels: ['screen'],
    onRejected: ({ uri, error }) => console.warn(uri, error),
  })
  const controller = new AbortController()

  for await (const item of client.watchMailbox({ signal: controller.signal })) {
    const arrival: MailItem = item
    await arrival.markRead()
    break
  }

  // @ts-expect-error Sync owns the discovery cursor; callers don't supply one.
  await client.syncMailbox({ cursor: 'cursor' })
  // @ts-expect-error Watching yields mail objects, not receive status wrappers.
  const statuses: AsyncIterable<{ status: string }> = client.watchMailbox()
  void synced
  void statuses
  const sent = await client.send({ to: ['bob.example'], text: 'Hello' })
  const mail = await client.getMail(sent.recordKey)

  if (mail) {
    await mail.markRead()
    await mail.archive()
    await mail.setNotes(null)
    const context: Envelope[] = mail.context
    await client.reply(
      mail.recordKey,
      { to: ['bob.example'], text: 'Reply' },
      {
        context: (recipient, envelope) =>
          recipient.did !== envelope.contents.sender,
      },
    )
    // @ts-expect-error Context policy must return a synchronous boolean.
    await client.send({ to: ['bob.example'] }, { context: async () => true })
    void context
    // @ts-expect-error No manual CID argument is needed for a mail action.
    await mail.markRead('cid')
  }

  const draft = await client.drafts.create({ text: 'Draft' })
  await draft.update({ subject: 'Edited', ancestors: [] })
  await draft.send({ context: 'omit' })
  const drafts: DraftPage = await client.drafts.list({
    limit: 25,
    signal: controller.signal,
  })
  await drafts.items[0]?.update({ text: 'Revised' })
  await client.drafts.list({ cursor: drafts.cursor })
  const labels: LabelPage = await client.labels.list({ limit: 50 })
  await labels.items[0]?.rename('Renamed')
  await client.labels.list({ cursor: labels.cursor })
  // @ts-expect-error Draft pages contain SavedDraft objects, not labels.
  const wrongPage: LabelPage = drafts
  // @ts-expect-error Listing options do not accept a mail view.
  await client.drafts.list({ view: 'inbox' })
  void wrongPage
  const label = await client.labels.create('Projects')
  await label.rename('Active projects')
  // @ts-expect-error State still has only inbox and outbox placements.
  await mail?.update({ placement: 'archive' })
}

void checkClientTypes

function checkAdapterTypes(
  source: MailboxSource,
  progress: MailboxProgressStore,
  adapter: AtmailAdapter,
) {
  const signal = new AbortController().signal
  void source.listWriters('mailbox', { signal })
  void source.getRepo('mailbox', 'did:example:bob', { signal })
  void source.listRepoOps('mailbox', 'did:example:bob', {
    since: 'revision',
    signal,
  })
  void source.waitForUpdate?.('mailbox', { after: 'revision', signal })
  void progress.save(
    {
      version: 1,
      mailbox: 'mailbox',
      store: 'store',
      writers: {},
    },
    { signal },
  )
  const query: MailQuery = { view: 'all', labels: ['trash'], limit: 25, signal }
  const page: Promise<MailSnapshotPage> | undefined = adapter.listMail?.(
    { ownerDid: 'did:example:alice', space: 'store' },
    query,
  )
  void page
  const recordQuery: RecordListQuery = { limit: 25, signal }
  const drafts:
    | Promise<RecordSnapshotPage<'network.atmail.draft'>>
    | undefined = adapter.listRecords?.(
    { ownerDid: 'did:example:alice', space: 'store' },
    'network.atmail.draft',
    recordQuery,
  )
  const labels:
    | Promise<RecordSnapshotPage<'network.atmail.label'>>
    | undefined = adapter.listRecords?.(
    { ownerDid: 'did:example:alice', space: 'store' },
    'network.atmail.label',
    recordQuery,
  )
  void adapter.listRecords?.(
    { ownerDid: 'did:example:alice', space: 'store' },
    // @ts-expect-error listRecords only reads the individually editable collections.
    'network.atmail.mail',
    recordQuery,
  )
  void drafts
  void labels
}

void checkAdapterTypes

function checkSessionConstructor(
  session: AtprotoSession,
  spaces: { mailbox: string; store: string },
) {
  new AtmailClient({ session, ...spaces })
  const options: AtmailClientOptions = { session, ...spaces }
  // @ts-expect-error Account identity comes from the authenticated session.
  options.did = 'did:example:alice'
  // @ts-expect-error Adapter injection is internal to tests.
  options.adapter = {} as AtmailAdapter
  // @ts-expect-error Resolver callbacks are not part of the public client API.
  options.resolveDid = async () => ({})
  // @ts-expect-error Public fetch overrides are not required or accepted.
  options.fetch = fetch
  new AtmailClient({
    ...spaces,
    // @ts-expect-error The old adapter-based constructor is no longer supported.
    did: 'did:example:alice',
    adapter: {} as AtmailAdapter,
  })
}

void checkSessionConstructor
