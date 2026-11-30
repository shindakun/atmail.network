import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fork } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { readFile, rm } from 'node:fs/promises'
import { deserialize } from 'node:v8'
import { fileURLToPath } from 'node:url'
import {
  AtmailError,
  SendError,
  WriteConflictError,
  type SendCheckpoint,
  type MailboxCheckpoint,
  type Envelope,
} from '@atmail/sdk'
import { SpacesCasUnavailableError } from '@atmail/sdk'
import { sdkFor } from '../../src/sdk.ts'
import {
  control,
  createActor,
  type Actor,
  type PdsName,
} from '../../src/client.ts'
import { fixture, eventually, type Trace } from '../support.ts'
import { waitForGate } from './races.ts'

test(
  'SDK: a session account change stops further writes through the public client',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const draft = await f.incoming.client.drafts.create({
      text: 'Authenticated session',
    })
    const before = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    ).length
    f.incoming.session.did = f.sender.did
    await assert.rejects(
      f.incoming.client.labels.create('Wrong account'),
      (error: unknown) =>
        error instanceof AtmailError && error.code === 'SessionChanged',
    )
    f.incoming.session.did = undefined
    await assert.rejects(
      f.incoming.client.drafts.list(),
      (error: unknown) =>
        error instanceof AtmailError && error.code === 'SessionChanged',
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.path === applyPath)
        .length,
      before,
    )
    const fresh = sdkFor(await f.recipient.device('fresh'), f.mailbox, f.store)
    assert.equal(
      (await fresh.client.drafts.get(draft.recordKey))?.value.contents.body
        .$type,
      'network.atmail.markdown',
    )
  },
)

test(
  'SDK: natural credential expiry renews access on the next sync',
  {
    timeout: 660_000,
    skip:
      process.env.ATMAIL_TEST_EXPIRY !== '1'
        ? 'Enable ATMAIL_TEST_EXPIRY=1 for real credential expiry.'
        : false,
  },
  async (t) => {
    const f = await setup()
    await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'before expiry',
    })
    await eventually(
      () => f.incoming.client.syncMailbox(),
      (r) => r.received === 1,
    )
    const original = await f.incoming.adapter.network.grant(f.mailbox, {})
    t.diagnostic(
      'Waiting for the actual issued credential lifetime; the next sync must renew it.',
    )
    while (Date.now() < original.expires + 6000) {
      await new Promise((resolve) => setTimeout(resolve, 1000))
    }
    await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'after expiry',
    })
    await eventually(
      () => f.incoming.client.syncMailbox(),
      (r) => r.received === 1,
    )
    const renewed = await f.incoming.adapter.network.grant(f.mailbox, {})
    assert.notEqual(renewed.token, original.token)
    assert(renewed.expires > original.expires)
    assert.equal((await f.incoming.client.listMail()).items.length, 2)
  },
)

const createPath = '/xrpc/com.atproto.space.createRecord'
const applyPath = '/xrpc/com.atproto.space.applyWrites'

test(
  'SDK: a lost sent-copy response recovers through resumeSend without more writes',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    let injected = false
    const sender = sdkFor(f.sender, f.senderMailbox, f.senderStore, {
      saveCheckpoint: async (checkpoint) => {
        if (checkpoint.copySaveAttempted && !injected) {
          injected = true
          await control('faults', [
            {
              id: 'sdk-lost-copy',
              target: 'pds-a.test',
              source: 'sender',
              path: applyPath,
              action: 'drop-response',
              remaining: 1,
            },
          ])
        }
      },
    })
    let interrupted: SendError | undefined
    try {
      await sender.client.send({
        to: [f.recipient.did],
        text: 'lost sent-copy response',
      })
    } catch (error) {
      assert(error instanceof SendError)
      interrupted = error
    }
    assert(interrupted?.checkpoint.copySaveAttempted)
    const before = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    ).length
    const fresh = sdkFor(
      await f.sender.device('fresh'),
      f.senderMailbox,
      f.senderStore,
    )
    const sent = await fresh.client.resumeSend(interrupted.checkpoint)
    assert.equal(sent.status, 'sent')
    assert.equal(
      (await fresh.client.listMail({ view: 'outbox' })).items.length,
      1,
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.path === applyPath)
        .length,
      before,
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.path === createPath)
        .length,
      1,
    )
  },
)

test(
  'SDK: aborting a stalled receive cancels IO and leaves no retained copy',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'cancel me',
      attachments: [
        {
          name: 'cancel.txt',
          mimeType: 'text/plain',
          bytes: new TextEncoder().encode('cancel this read'),
        },
      ],
    })
    const uri = f.checkpoint().prepared.deliveries[0].uri
    await control('faults', [
      {
        id: 'sdk-abort-blob',
        target: 'pds-a.test',
        source: 'client-a',
        path: '/xrpc/com.atproto.space.getBlob',
        action: 'hold-request',
        remaining: 1,
      },
    ])
    const controller = new AbortController()
    const pending = f.incoming.client
      .receive(uri, { signal: controller.signal })
      .catch((error) => error)
    await waitForGate('sdk-abort-blob')
    controller.abort()
    assert((await pending) instanceof Error)
    await control('release', { id: 'sdk-abort-blob', forward: false })
    assert.equal((await f.incoming.client.listMail()).items.length, 0)
    assert.equal((await f.incoming.client.receive(uri)).status, 'received')
  },
)

async function setup(
  senderPds: PdsName = 'pds-a',
  recipientPds: PdsName = 'pds-b',
) {
  const f = await fixture(senderPds, recipientPds)
  const senderMailbox = await f.sender.createSpace('mailbox')
  const senderStore = await f.sender.createSpace('store')
  await advertise(f.sender, senderMailbox)
  let checkpoint: SendCheckpoint | undefined
  let progress: MailboxCheckpoint | null = null
  const mailboxProgress = {
    load: async () => structuredClone(progress),
    save: async (value: MailboxCheckpoint) => {
      progress = structuredClone(value)
    },
  }
  const outgoing = sdkFor(f.sender, senderMailbox, senderStore, {
    saveCheckpoint: async (value) => {
      checkpoint = structuredClone(value)
    },
  })
  const incoming = sdkFor(f.recipient, f.mailbox, f.store, { mailboxProgress })
  return {
    ...f,
    senderMailbox,
    senderStore,
    outgoing,
    incoming,
    mailboxProgress,
    checkpoint: () => {
      assert(checkpoint)
      return structuredClone(checkpoint)
    },
    progress: () => structuredClone(progress),
  }
}

async function advertise(actor: Actor, mailbox: string, versions = [1]) {
  await actor.call(
    'com.atproto.repo.putRecord',
    {
      repo: actor.did,
      collection: 'network.atmail.declaration',
      rkey: 'self',
      record: { $type: 'network.atmail.declaration', versions, mailbox },
      validate: false,
    },
    'POST',
  )
}

for (const recipientPds of ['pds-a', 'pds-b'] as const) {
  test(
    'SDK: send, sync, list and independent-device receive on ' + recipientPds,
    { timeout: 60_000 },
    async () => {
      const f = await setup('pds-a', recipientPds)
      const bytes = new TextEncoder().encode('SDK retained bytes')
      const sent = await f.outgoing.client.send({
        to: [f.recipient.did],
        subject: 'Through the SDK',
        text: 'Hello',
        attachments: [{ name: 'hello.txt', mimeType: 'text/plain', bytes }],
      })
      assert.equal(sent.status, 'sent')
      const outbox = await f.outgoing.client.listMail({ view: 'outbox' })
      assert.equal(outbox.items.length, 1)
      assert.equal(outbox.items[0].recordKey, sent.recordKey)
      assert.deepEqual(
        outbox.items[0].mail.recipients?.map((r) => r.did),
        [f.recipient.did],
      )
      await eventually(
        () => f.incoming.client.syncMailbox(),
        (result) => result.received === 1,
      )
      const inbox = await f.incoming.client.listMail()
      assert.equal(inbox.items.length, 1)
      assert.equal(inbox.items[0].recordKey, sent.recordKey)
      assert.equal(inbox.items[0].mail.recipients, undefined)
      const blob = (inbox.items[0].envelope as Envelope).attachments[0]
      assert.deepEqual(
        await f.incoming.adapter.readBlob(blob, {
          space: f.store,
          writer: f.recipient.did,
          maxBytes: blob.size,
        }),
        bytes,
      )
      const second = sdkFor(
        await f.recipient.device('client-b'),
        f.mailbox,
        f.store,
      )
      const duplicate = await second.client.receive(
        f.checkpoint().prepared.deliveries[0].uri,
      )
      assert.equal(duplicate.status, 'duplicate')
      assert.equal((await second.client.listMail()).items.length, 1)
    },
  )
}

test(
  'SDK: Bcc fan-out remains private and interrupted publication resumes from the SDK checkpoint',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const hidden = await createActor('pds-c', 'hidden')
    const hiddenMailbox = await hidden.createSpace('mailbox')
    const hiddenStore = await hidden.createSpace('store')
    await advertise(hidden, hiddenMailbox)
    // Fail discovery before publication; then exercise full fan-out through send.
    await advertise(hidden, hiddenMailbox, [2])
    await assert.rejects(
      f.outgoing.client.send({
        to: [f.recipient.did],
        bcc: [hidden.did],
        text: 'private',
      }),
      (error: unknown) =>
        error instanceof AtmailError && error.code === 'UnsupportedVersion',
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.path === createPath)
        .length,
      0,
    )
    await advertise(hidden, hiddenMailbox)
    await control('faults', [
      {
        id: 'lost-first-sdk-publication',
        target: 'pds-a.test',
        source: 'sender',
        path: createPath,
        action: 'drop-response',
        remaining: 1,
      },
    ])
    let interrupted: SendError | undefined
    try {
      await f.outgoing.client.send({
        to: [f.recipient.did],
        bcc: [hidden.did],
        text: 'private',
      })
    } catch (error) {
      assert(error instanceof SendError)
      interrupted = error
    }
    assert(interrupted)
    const fresh = sdkFor(
      await f.sender.device('resumed-sender'),
      f.senderMailbox,
      f.senderStore,
    )
    const sent = await fresh.client.resumeSend(interrupted.checkpoint)
    assert.equal(sent.status, 'sent')
    const checkpoint = interrupted.checkpoint
    const visible = await f.incoming.client.receive(
      checkpoint.prepared.deliveries.find(
        (d) => d.recipient.did === f.recipient.did,
      )!.uri,
    )
    const hiddenClient = sdkFor(hidden, hiddenMailbox, hiddenStore)
    const privateResult = await hiddenClient.client.receive(
      checkpoint.prepared.deliveries.find(
        (d) => d.recipient.did === hidden.did,
      )!.uri,
    )
    assert(
      visible.status !== 'alreadyDeleted' &&
        privateResult.status !== 'alreadyDeleted',
    )
    assert(!JSON.stringify(visible.mail.envelope).includes(hidden.did))
    assert(!JSON.stringify(privateResult.mail.envelope).includes(hidden.did))
    const copy = await fresh.client.getMail(sent.recordKey)
    assert.deepEqual(
      new Set(copy?.mail.recipients?.map((r) => r.did)),
      new Set([f.recipient.did, hidden.did]),
    )
    const publications = (await control<Trace[]>('traces')).filter(
      (t) => t.path === createPath && t.forwarded,
    )
    assert.equal(publications.length, 2)
  },
)

test(
  'SDK: incremental sync, history loss, restart recovery and keyset mail pagination',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const first = await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'one',
    })
    await eventually(
      () => f.incoming.client.syncMailbox(),
      (r) => r.received === 1,
    )
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'two' })
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'three' })
    await eventually(
      () => f.incoming.client.syncMailbox(),
      (r) => r.received === 2,
    )
    assert(
      (await control<Trace[]>('traces')).some((t) =>
        t.path.endsWith('.listRepoOps'),
      ),
    )
    const page = await f.incoming.client.listMail({ limit: 1 })
    assert(page.cursor)
    const rest = await f.incoming.client.listMail({
      limit: 100,
      cursor: page.cursor,
    })
    assert.equal(rest.items.length, 2)
    assert.equal(
      new Set([...page.items, ...rest.items].map((m) => m.recordKey)).size,
      3,
    )
    await assert.rejects(
      f.incoming.client.listMail({ view: 'outbox', cursor: page.cursor }),
      (e: unknown) =>
        e instanceof AtmailError && e.code === 'InvalidMailCursor',
    )
    await f.sender.call(
      'com.atproto.space.clearRecords',
      { space: f.mailbox, repo: f.sender.did },
      'POST',
    )
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'four' })
    await eventually(
      () => f.incoming.client.syncMailbox(),
      (r) => r.received === 1,
    )
    const restarted = sdkFor(
      await f.recipient.device('client-b'),
      f.mailbox,
      f.store,
      { mailboxProgress: f.mailboxProgress },
    )
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'five' })
    await eventually(
      () => restarted.client.syncMailbox(),
      (r) => r.received === 1,
    )
    assert.equal((await restarted.client.listMail()).items.length, 5)
    assert(await restarted.client.getMail(first.recordKey))
  },
)

test(
  'SDK: corrupt sync leaves progress unchanged and a verified retry succeeds',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'authenticated',
    })
    await control('faults', [
      {
        id: 'sdk-corrupt',
        target: 'pds-a.test',
        source: 'client-a',
        path: '/xrpc/com.atproto.space.getRepo',
        action: 'corrupt',
      },
    ])
    await eventually(
      () => f.credential.writers(),
      (writers) => writers.some((w) => w.repo === f.sender.did),
    )
    const baseline = f.progress()
    await assert.rejects(f.incoming.client.syncMailbox())
    assert.deepEqual(f.progress(), baseline)
    assert.equal((await f.incoming.client.listMail()).items.length, 0)
    await control('faults', [])
    assert.equal((await f.incoming.client.syncMailbox()).received, 1)
  },
)

test(
  'SDK: drafts and labels create/list/get; CAS-dependent actions issue no writes',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const draft = await f.incoming.client.drafts.create({
      to: [f.sender.did],
      text: 'draft',
    })
    const label = await f.incoming.client.labels.create('Work')
    await f.incoming.client.labels.create('Alpha')
    const draft2 = await f.incoming.client.drafts.create({
      text: 'second draft',
    })
    const drafts = await f.incoming.client.drafts.list({ limit: 1 })
    assert(drafts.cursor)
    assert.equal(
      (await f.incoming.client.drafts.list({ cursor: drafts.cursor })).items
        .length,
      1,
    )
    assert.deepEqual(
      new Set(
        (await f.incoming.client.drafts.list()).items.map((d) => d.recordKey),
      ),
      new Set([draft.recordKey, draft2.recordKey]),
    )
    const labels = await f.incoming.client.labels.list({ limit: 1 })
    assert.equal(labels.items[0].name, 'Alpha')
    assert(labels.cursor)
    assert.equal(
      (await f.incoming.client.labels.list({ cursor: labels.cursor })).items[0]
        .name,
      'Work',
    )
    assert.equal(
      (await f.incoming.client.drafts.get(draft.recordKey))?.value.contents.body
        .$type,
      'network.atmail.markdown',
    )
    assert.equal((await f.incoming.client.labels.get(label.id))?.name, 'Work')
    const sent = await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'gate me',
    })
    const received = await f.incoming.client.receive(
      f.checkpoint().prepared.deliveries[0].uri,
    )
    assert(received.status !== 'alreadyDeleted')
    const before = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    ).length
    for (const action of [
      () => draft.update({ text: 'changed' }),
      () => draft.delete(),
      () => label.rename('Changed'),
      () => label.delete(),
      () => received.mail.markRead(),
      () => received.mail.archive(),
      () => received.mail.delete(),
    ]) {
      await assert.rejects(action(), SpacesCasUnavailableError)
    }
    const after = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    ).length
    assert.equal(after, before)
    assert.equal(
      (await f.incoming.client.getMail(sent.recordKey))?.state.read,
      false,
    )
  },
)

test(
  'SDK: competing receives deduplicate and retained markers recover on a fresh device',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'race' })
    const uri = f.checkpoint().prepared.deliveries[0].uri
    const second = sdkFor(
      await f.recipient.device('client-b'),
      f.mailbox,
      f.store,
    )
    const results = await Promise.allSettled([
      f.incoming.client.receive(uri),
      second.client.receive(uri),
    ])
    assert(results.some((r) => r.status === 'fulfilled'))
    for (const result of results) {
      if (result.status === 'rejected') {
        assert(result.reason instanceof WriteConflictError)
      }
    }
    const fresh = sdkFor(await f.recipient.device('fresh'), f.mailbox, f.store)
    assert.equal((await fresh.client.receive(uri)).status, 'duplicate')
    assert.equal((await fresh.client.listMail()).items.length, 1)
    const rows = (
      await (await f.recipient.authorize(f.store)).snapshot(f.recipient.did)
    ).records
    assert.equal(
      rows.filter((r) => r.collection === 'network.atmail.adapter.retention')
        .length,
      1,
    )
  },
)

test(
  'SDK: portable deleted markers suppress import; self-mail merges remain gated',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const sent = await f.outgoing.client.send({
      to: [f.recipient.did],
      text: 'previously deleted',
    })
    const contents = f.checkpoint().prepared.envelope.contents
    await f.recipient.call(
      'com.atproto.space.createRecord',
      {
        space: f.store,
        repo: f.recipient.did,
        collection: 'network.atmail.adapter.retention',
        rkey: sent.recordKey,
        validate: false,
        record: {
          $type: 'network.atmail.adapter.retention',
          version: 1,
          sender: f.sender.did,
          messageId: contents.messageId,
          recipient: f.recipient.did,
          status: 'deleted',
        },
      },
      'POST',
    )
    const fresh = sdkFor(await f.recipient.device('fresh'), f.mailbox, f.store)
    assert.equal(
      (await fresh.client.receive(f.checkpoint().prepared.deliveries[0].uri))
        .status,
      'alreadyDeleted',
    )
    assert.equal((await fresh.client.listMail()).items.length, 0)
    const self = await f.outgoing.client.send({
      to: [f.sender.did],
      text: 'self',
    })
    await assert.rejects(
      f.outgoing.client.receive(f.checkpoint().prepared.deliveries[0].uri),
      SpacesCasUnavailableError,
    )
    assert.equal(
      (await f.outgoing.client.getMail(self.recordKey))?.state.placement,
      'outbox',
    )
  },
)

test(
  'SDK: confirmed publication is not recreated after cleanup; ambiguous absence fails closed',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'cleanup' })
    const checkpoint = f.checkpoint()
    const delivery = checkpoint.prepared.deliveries[0]
    await f.sender.call(
      'com.atproto.space.deleteRecord',
      {
        space: f.mailbox,
        repo: f.sender.did,
        collection: 'network.atmail.delivery',
        rkey: delivery.recordKey,
      },
      'POST',
    )
    const fresh = sdkFor(
      await f.sender.device('fresh'),
      f.senderMailbox,
      f.senderStore,
    )
    assert.deepEqual(
      await fresh.adapter.publishDelivery(delivery, checkpoint.blobs),
      checkpoint.publications[0],
    )
    await control('faults', [
      {
        id: 'sdk-no-commit',
        target: 'pds-a.test',
        source: 'sender',
        path: createPath,
        action: 'drop-request',
        remaining: 1,
      },
    ])
    let error: SendError | undefined
    try {
      await f.outgoing.client.send({ to: [f.recipient.did], text: 'uncertain' })
    } catch (e) {
      assert(e instanceof SendError)
      error = e
    }
    assert(error)
    await assert.rejects(
      fresh.client.resumeSend(error.checkpoint),
      (e: unknown) =>
        e instanceof SendError &&
        e.cause instanceof AtmailError &&
        e.cause.code === 'PublicationUncertain',
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.path === createPath)
        .length,
      2,
    )
  },
)

test(
  'SDK: watch polls for new mail and releases its wait when cancelled',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const controller = new AbortController()
    const watch = f.incoming.client.watchMailbox({
      signal: controller.signal,
      pollIntervalMs: 50,
    })
    const first = watch.next()
    await f.outgoing.client.send({ to: [f.recipient.did], text: 'watch' })
    const received = await first
    assert(!received.done)
    const next = watch.next()
    controller.abort()
    assert.deepEqual(await next, { value: undefined, done: true })
    assert.equal((await f.incoming.client.listMail()).items.length, 1)
  },
)

test(
  'SDK: a SIGKILLed sender resumes its persisted SDK checkpoint without double publication',
  { timeout: 60_000 },
  async () => {
    const f = await setup()
    const checkpoint = '/tmp/sdk-send-' + randomUUID() + '.bin'
    await control('faults', [
      {
        id: 'sdk-crash',
        target: 'pds-a.test',
        source: 'sender',
        path: createPath,
        action: 'hold-response',
        remaining: 1,
      },
    ])
    const child = fork(
      fileURLToPath(new URL('../sdk-worker.ts', import.meta.url)),
      { execArgv: [], stdio: ['ignore', 'ignore', 'ignore', 'ipc'] },
    )
    const exited = new Promise<NodeJS.Signals | null>((resolve) =>
      child.once('exit', (_code, signal) => resolve(signal)),
    )
    child.send({
      actor: f.sender,
      mailbox: f.senderMailbox,
      store: f.senderStore,
      recipient: f.recipient.did,
      checkpoint,
    })
    try {
      await waitForGate('sdk-crash')
      child.kill('SIGKILL')
      assert.equal(await exited, 'SIGKILL')
      await control('release', { id: 'sdk-crash', forward: false })
      const saved = deserialize(await readFile(checkpoint)) as SendCheckpoint
      assert.equal(saved.publications.length, 0)
      const fresh = sdkFor(
        await f.sender.device('restarted'),
        f.senderMailbox,
        f.senderStore,
      )
      assert.equal((await fresh.client.resumeSend(saved)).status, 'sent')
      assert.equal(
        (await fresh.client.listMail({ view: 'outbox' })).items.length,
        1,
      )
      assert.equal(
        (await control<Trace[]>('traces')).filter(
          (t) => t.path === createPath && t.forwarded,
        ).length,
        1,
      )
    } finally {
      if (child.exitCode === null && child.signalCode === null) {
        child.kill('SIGKILL')
      }
      await exited
      await rm(checkpoint, { force: true })
      await rm(checkpoint + '.tmp', { force: true })
    }
  },
)

test(
  'SDK: a new participant retains ancestry and forwarded attachments across three PDSes',
  { timeout: 60_000 },
  async () => {
    const f = await setup('pds-a', 'pds-b')
    const carol = await createActor('pds-c', 'new-participant')
    const carolMailbox = await carol.createSpace('mailbox')
    const carolStore = await carol.createSpace('store')
    await advertise(carol, carolMailbox)
    const receiving = sdkFor(carol, carolMailbox, carolStore)
    const bytes = new TextEncoder().encode(
      'Original attachment retained as forwarded context',
    )
    const first = await f.outgoing.client.send({
      to: [f.recipient.did],
      subject: 'Before Carol joined',
      text: 'Original context',
      attachments: [{ name: 'original.txt', mimeType: 'text/plain', bytes }],
    })
    const firstDelivery = f.checkpoint().prepared.deliveries[0]
    await eventually(
      () => f.incoming.client.syncMailbox(),
      (result) => result.received === 1,
    )
    const second = await f.incoming.client.reply(
      first.recordKey,
      { to: [f.sender.did], text: 'Reply before Carol joined' },
      { context: 'omit' },
    )
    await eventually(
      () => f.outgoing.client.syncMailbox(),
      (result) => result.received === 1,
    )
    const third = await f.outgoing.client.reply(
      second.recordKey,
      {
        to: [f.recipient.did],
        cc: [carol.did],
        text: 'Adding Carol with context',
      },
      {
        context: (recipient, envelope) =>
          envelope.contents.sender !== recipient.did &&
          ![...envelope.contents.to, ...envelope.contents.cc].includes(
            recipient.did,
          ),
      },
    )
    const checkpoint = f.checkpoint()
    const bobDelivery = checkpoint.prepared.deliveries.find(
      (item) => item.recipient.did === f.recipient.did,
    )!
    const carolDelivery = checkpoint.prepared.deliveries.find(
      (item) => item.recipient.did === carol.did,
    )!
    assert.equal(bobDelivery.value.context, undefined)
    assert.equal(carolDelivery.value.context?.length, 2)
    assert.equal(
      bobDelivery.value.envelopeCid.$link,
      carolDelivery.value.envelopeCid.$link,
    )
    assert.notEqual(bobDelivery.cid, carolDelivery.cid)
    await eventually(
      () => receiving.client.syncMailbox(),
      (result) => result.received === 1,
    )
    const item = await receiving.client.getMail(third.recordKey)
    assert(item)
    assert.equal(item.context.length, 2)
    assert.equal(
      (item.envelope as Envelope).contents.ancestors?.at(-1)?.envelopeCid.$link,
      second.envelopeCid,
    )
    assert.equal(await receiving.client.getMail(first.recordKey), null)
    assert.equal(await receiving.client.getMail(second.recordKey), null)
    for (const delivery of [firstDelivery, carolDelivery]) {
      await f.sender.call(
        'com.atproto.space.deleteRecord',
        {
          space: delivery.recipient.mailbox,
          repo: f.sender.did,
          collection: 'network.atmail.delivery',
          rkey: delivery.recordKey,
        },
        'POST',
      )
    }
    // Neither original author is reachable. A fresh client reads the retained
    // context and its bytes exclusively from Carol's private store.
    await control(
      'faults',
      ['pds-a.test', 'pds-b.test'].map((target) => ({
        id: 'context-author-unavailable-' + target,
        target,
        action: 'status',
        status: 503,
      })),
    )
    const fresh = sdkFor(
      await carol.device('fresh-context'),
      carolMailbox,
      carolStore,
    )
    const retained = await fresh.client.getMail(third.recordKey)
    assert(retained)
    const blob = retained.context[0].attachments[0]
    assert.deepEqual(
      await fresh.adapter.readBlob(blob, {
        space: carolStore,
        writer: carol.did,
        maxBytes: blob.size,
      }),
      bytes,
    )
    assert.equal((await fresh.client.listMail()).items.length, 1)
  },
)
