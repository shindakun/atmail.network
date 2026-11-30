import { AtmailClientCore as AtmailClient } from '../dist/internal/client.js'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { WriteConflictError } from '../dist/index.js'
import {
  SyncAdapter,
  ProgressMemory,
  mailbox,
  store,
} from './support/mailbox-source.mjs'

const alice = 'did:example:alice'
const bob = 'did:example:bob'
const carol = 'did:example:carol'
const dave = 'did:example:dave'
const clientFor = (adapter, did = bob, extra = {}) =>
  new AtmailClient({
    adapter,
    did,
    mailbox: mailbox(did),
    store: store(did),
    ...extra,
  })
const send = (adapter, sender = alice, extra = {}) =>
  clientFor(adapter, sender).send({ to: [bob], text: 'Hello', ...extra })
const snapshotCalls = (source) =>
  source.calls.filter((call) => call[0] === 'snapshot')
const operationCalls = (source) =>
  source.calls.filter((call) => call[0] === 'operations')
const zero = {
  received: 0,
  duplicates: 0,
  alreadyDeleted: 0,
  rejected: 0,
  unavailable: 0,
}

test('initial sync discovers paginated writers and imports records without refetching each delivery', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const client = clientFor(adapter, bob, { mailboxProgress: progress })
  const sent = []

  for (const sender of [alice, carol, dave]) {
    sent.push(await send(adapter, sender))
  }

  await adapter.addRecord(alice, 'org.example.unrelated', 'ignored', {
    $type: 'org.example.unrelated',
    text: 'Not mail',
  })
  assert.deepEqual(await client.syncMailbox(), { ...zero, received: 3 })
  assert.equal(snapshotCalls(adapter.mailboxSync).length, 3)
  assert(
    adapter.mailboxSync.calls.filter((call) => call[0] === 'writers').length >=
      2,
  )
  assert.equal(
    adapter.events.filter((event) => event[0] === 'getDelivery').length,
    0,
  )

  for (const item of sent) {
    const mail = await client.getMail(item.recordKey)
    assert.equal(mail.state.placement, 'inbox')
    assert.equal(mail.state.read, false)
  }

  assert.equal(Object.keys(progress.value.writers).length, 3)
  assert(progress.value.spaceCursor)
  assert(progress.value.lastSyncedAt)
  assert.deepEqual(await client.syncMailbox(), zero)
  assert.equal(snapshotCalls(adapter.mailboxSync).length, 3)
})

test('restart resumes per-repo revisions, paginates operations, and ignores transport deletion', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const first = clientFor(adapter, bob, { mailboxProgress: progress })
  const initial = await send(adapter)
  await first.syncMailbox()
  const oldRevision = progress.value.writers[alice]

  for (let index = 0; index < 5; index++) {
    await send(adapter, alice, { text: `New ${index}` })
  }

  const original = [...adapter.deliveries.values()][0]
  const rkey = original.uri.split('/').at(-1)
  adapter.mailboxSync.put(alice, {
    collection: 'network.atmail.delivery',
    rkey,
    cid: null,
  })
  const restarted = clientFor(adapter, bob, { mailboxProgress: progress })
  assert.deepEqual(await restarted.syncMailbox(), { ...zero, received: 5 })
  assert.equal(snapshotCalls(adapter.mailboxSync).length, 1)
  assert.equal(operationCalls(adapter.mailboxSync).length, 3)
  assert(
    operationCalls(adapter.mailboxSync).every(
      (call) => call[2].since === oldRevision,
    ),
  )
  assert(
    await restarted.getMail(initial.recordKey),
    'transport cleanup cannot delete the retained copy',
  )
})

test('truncated history falls back to a verified full repository snapshot', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await send(adapter)
  await client.syncMailbox()
  await send(adapter)
  adapter.mailboxSync.forgetHistory(alice)
  await send(adapter)
  assert.deepEqual(await client.syncMailbox(), {
    ...zero,
    received: 2,
    duplicates: 1,
  })
  assert.equal(snapshotCalls(adapter.mailboxSync).length, 2)
  assert.equal(operationCalls(adapter.mailboxSync).length, 1)
})

test('old writer cursors trigger full enumeration and forget missing writers without deleting retained mail', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const client = clientFor(adapter, bob, { mailboxProgress: progress })
  const old = await send(adapter)
  await client.syncMailbox()
  progress.value.lastSyncedAt = '2000-01-01T00:00:00Z'
  adapter.mailboxSync.removeWriter(alice, true)
  await send(adapter, carol)
  adapter.mailboxSync.calls = []
  const restarted = clientFor(adapter, bob, { mailboxProgress: progress })
  assert.equal((await restarted.syncMailbox()).received, 1)
  assert.equal(
    adapter.mailboxSync.calls.find((call) => call[0] === 'writers')[1].cursor,
    undefined,
  )
  assert.equal(progress.value.writers[alice], undefined)
  assert(await restarted.getMail(old.recordKey))
})

test('explicit full sync rechecks unchanged repositories while deleted copies stay deleted', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  const sent = await send(adapter)
  await client.syncMailbox()
  const mail = await client.getMail(sent.recordKey)
  await mail.delete()
  assert.deepEqual(await client.syncMailbox({ full: true }), {
    ...zero,
    alreadyDeleted: 1,
  })
  assert.equal(await client.getMail(sent.recordKey), null)
})

test('partial import failure retains safe progress and retries the uncompleted repository', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const client = clientFor(adapter, bob, { mailboxProgress: progress })
  const first = await send(adapter)
  const second = await send(adapter)
  let fail = true
  adapter.beforeCommit = async (plan) => {
    if (
      fail &&
      plan.store.ownerDid === bob &&
      plan.checks[0].recordKey === second.recordKey
    ) {
      throw new Error('store unavailable')
    }
  }

  await assert.rejects(client.syncMailbox(), /store unavailable/)
  assert(await client.getMail(first.recordKey))
  assert.equal(progress.value?.writers[alice], undefined)
  fail = false
  assert.deepEqual(await client.syncMailbox(), {
    ...zero,
    received: 1,
    duplicates: 1,
  })
})

test('checkpoint persistence failure replays imports without duplicate mail', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const client = clientFor(adapter, bob, { mailboxProgress: progress })
  await send(adapter)
  progress.beforeSave = async () => {
    throw new Error('disk full')
  }

  await assert.rejects(client.syncMailbox(), /disk full/)
  assert.equal(progress.value, null)
  progress.beforeSave = undefined
  assert.deepEqual(await client.syncMailbox(), { ...zero, duplicates: 1 })
})

test('malformed Atmail records are reported without blocking later deliveries', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await adapter.addRecord(alice, 'network.atmail.delivery', 'bad', {
    $type: 'network.atmail.delivery',
    version: 1,
  })
  await send(adapter)
  const rejected = []
  assert.deepEqual(
    await client.syncMailbox({
      onRejected: (item) => {
        rejected.push(item)
      },
    }),
    { ...zero, received: 1, rejected: 1 },
  )
  assert.equal(rejected.length, 1)
  assert(rejected[0].uri.endsWith('/network.atmail.delivery/bad'))
  assert(rejected[0].error instanceof Error)
  assert.deepEqual(await client.syncMailbox(), zero)
})

test('missing operation values fetch the current record and tolerate transport cleanup', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await send(adapter)
  await client.syncMailbox()
  await send(adapter)
  await send(adapter)
  const removed = [...adapter.deliveries.keys()].at(-1)
  adapter.deliveries.delete(removed)
  adapter.mailboxSync.missingValues = true
  assert.deepEqual(await client.syncMailbox(), {
    ...zero,
    received: 1,
    unavailable: 1,
  })
  assert.equal(
    adapter.events.filter((event) => event[0] === 'getDelivery').length,
    2,
  )
})

test('a missing source repository is treated as empty, while authorization failures stop sync', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await send(adapter)
  adapter.mailboxSync.repos.delete(alice)
  assert.deepEqual(await client.syncMailbox(), zero)
  await send(adapter, carol)
  adapter.mailboxSync.beforeSnapshot = async () => {
    throw new Error('credential expired')
  }

  await assert.rejects(client.syncMailbox(), /credential expired/)
})

test('wrong repository identity or mismatched record CIDs stop sync rather than marking progress', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await send(adapter)
  const getRepo = adapter.mailboxSync.getRepo.bind(adapter.mailboxSync)
  adapter.mailboxSync.getRepo = async (...args) => ({
    ...(await getRepo(...args)),
    repo: carol,
  })
  await assert.rejects(client.syncMailbox(), { code: 'InvalidRepoIdentity' })
  adapter.mailboxSync.getRepo = getRepo
  const entry = [...adapter.mailboxSync.repos.get(alice).records.values()][0]
  const original = structuredClone(entry.value)
  entry.value.createdAt = '2000-01-01T00:00:00Z'
  await assert.rejects(client.syncMailbox(), { code: 'DeliveryCidMismatch' })
  entry.value = original
  assert.equal((await client.syncMailbox()).received, 1)
})

test('bad pagination and checkpoints fail without an infinite loop or cross-mailbox imports', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const client = clientFor(adapter, bob, { mailboxProgress: progress })
  await send(adapter)
  const list = adapter.mailboxSync.listWriters.bind(adapter.mailboxSync)
  const repeated = await list(mailbox(bob), {})
  adapter.mailboxSync.listWriters = async () => repeated
  await assert.rejects(client.syncMailbox(), { code: 'InvalidWriterOrder' })
  adapter.mailboxSync.listWriters = list
  progress.value.mailbox = mailbox(carol)
  await assert.rejects(
    clientFor(adapter, bob, { mailboxProgress: progress }).syncMailbox(),
    { code: 'InvalidMailboxCheckpoint' },
  )
})

test('invalid import options fail before scanning and do not discard valid mail', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await send(adapter)
  await assert.rejects(client.syncMailbox({ labels: ['invalid'] }), {
    code: 'InvalidLabel',
  })
  assert.equal(adapter.mailboxSync.calls.length, 0)
  assert.equal((await client.syncMailbox()).received, 1)
})

test('watch catches up, wakes on notifications, yields only new mail, and cleans up on break', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  const old = await send(adapter)
  const iterator = client.watchMailbox({ pollIntervalMs: 10000 })
  const first = await iterator.next()
  assert.equal(first.value.recordKey, old.recordKey)
  const next = iterator.next()
  const fresh = await send(adapter, carol)
  assert.equal((await next).value.recordKey, fresh.recordKey)
  await iterator.return()
  assert.equal(adapter.mailboxSync.listeners.size, 0)
  await client.syncMailbox()
})

test(
  'watch polls when notifications are unavailable or lost',
  { timeout: 2000 },
  async () => {
    for (const missing of [false, true]) {
      const adapter = new SyncAdapter(bob)
      adapter.mailboxSync.notifications = false

      if (missing) {
        adapter.mailboxSync.waitForUpdate = undefined
      }

      const client = clientFor(adapter)
      const controller = new AbortController()
      const iterator = client.watchMailbox({
        signal: controller.signal,
        pollIntervalMs: 5,
      })
      const pending = iterator.next()
      await new Promise((resolve) => setTimeout(resolve, 15))
      const sent = await send(adapter)
      assert.equal((await pending).value.recordKey, sent.recordKey)
      controller.abort()
      assert.equal((await iterator.next()).done, true)
      assert.equal(adapter.mailboxSync.listeners.size, 0)
    }
  },
)

test('watch cancels while waiting and refuses a competing sync worker', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  const controller = new AbortController()
  let reached
  const waiting = new Promise((resolve) => {
    reached = resolve
  })
  const wait = adapter.mailboxSync.waitForUpdate.bind(adapter.mailboxSync)
  adapter.mailboxSync.waitForUpdate = (...args) => {
    reached()

    return wait(...args)
  }

  const iterator = client.watchMailbox({
    signal: controller.signal,
    pollIntervalMs: 10000,
  })
  const pending = iterator.next()
  await waiting
  await assert.rejects(client.syncMailbox(), { code: 'MailboxSyncInProgress' })
  controller.abort()
  assert.equal((await pending).done, true)
  assert.equal(adapter.mailboxSync.listeners.size, 0)
  await client.syncMailbox()
})

test(
  'cancellation during a source read stops promptly even if the adapter ignores its signal',
  { timeout: 2000 },
  async () => {
    const adapter = new SyncAdapter(bob)
    const client = clientFor(adapter)
    let entered
    const started = new Promise((resolve) => {
      entered = resolve
    })
    adapter.mailboxSync.beforeWriters = async () => {
      entered()
      await new Promise(() => {})
    }

    const controller = new AbortController()
    const pending = client.syncMailbox({ signal: controller.signal })
    await started
    controller.abort()
    await assert.rejects(pending, { name: 'AbortError' })
    adapter.mailboxSync.beforeWriters = undefined
    assert.deepEqual(await client.syncMailbox(), zero)
  },
)

test('an import create collision is re-read once without resetting existing state', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  const sent = await send(adapter)
  const uri = [...adapter.deliveries.keys()][0]
  let raced = false
  adapter.beforeCommit = async (plan) => {
    if (!raced && plan.store.ownerDid === bob) {
      raced = true
      adapter.beforeCommit = undefined
      const incoming = await client.receive(uri)
      await incoming.mail.archive()
      throw new WriteConflictError()
    }
  }

  assert.deepEqual(await client.syncMailbox(), { ...zero, duplicates: 1 })
  assert.deepEqual((await client.getMail(sent.recordKey)).state.labels, [
    'archive',
  ])
})

test('a repo behind its announced revision cannot advance discovery progress', async () => {
  const adapter = new SyncAdapter(bob)
  const progress = new ProgressMemory()
  const client = clientFor(adapter, bob, { mailboxProgress: progress })
  await send(adapter)
  const stale = await adapter.mailboxSync.getRepo(mailbox(bob), alice, {})
  await send(adapter)
  const getRepo = adapter.mailboxSync.getRepo.bind(adapter.mailboxSync)
  adapter.mailboxSync.getRepo = async () => stale
  await assert.rejects(client.syncMailbox(), { code: 'RepoBehindAnnouncement' })
  assert.equal(progress.value, null)
  adapter.mailboxSync.getRepo = getRepo
  assert.equal((await client.syncMailbox()).received, 2)

  await send(adapter)
  const listOps = adapter.mailboxSync.listRepoOps.bind(adapter.mailboxSync)
  const known = progress.value.writers[alice]
  adapter.mailboxSync.listRepoOps = async () => ({
    space: mailbox(bob),
    repo: alice,
    revision: known,
    operations: [],
  })
  await assert.rejects(client.syncMailbox(), { code: 'RepoBehindAnnouncement' })
  assert.equal(progress.value.writers[alice], known)
  adapter.mailboxSync.listRepoOps = listOps
  assert.equal((await client.syncMailbox()).received, 1)
})

test('incremental sync can reach a newer commit while paging a live repository', async () => {
  const adapter = new SyncAdapter(bob)
  const client = clientFor(adapter)
  await send(adapter)
  await client.syncMailbox()
  await send(adapter)
  await send(adapter)
  adapter.mailboxSync.operationPageSize = 1
  const listOps = adapter.mailboxSync.listRepoOps.bind(adapter.mailboxSync)
  let advanced = false
  adapter.mailboxSync.listRepoOps = async (...args) => {
    const page = await listOps(...args)

    if (page.cursor === undefined && !advanced) {
      advanced = true
      await send(adapter)
      const state = adapter.mailboxSync.repos.get(alice)
      page.operations.push(structuredClone(state.history.at(-1).operation))
      page.revision = state.revision
    }

    return page
  }

  assert.equal((await client.syncMailbox()).received, 3)
  assert.deepEqual(await client.syncMailbox(), zero)
})

test(
  'abort closes a snapshot stream without waiting for an uncooperative pending read',
  { timeout: 2000 },
  async () => {
    const adapter = new SyncAdapter(bob)
    const client = clientFor(adapter)
    await send(adapter)
    const snapshot = await adapter.mailboxSync.getRepo(mailbox(bob), alice, {})
    let started
    let release
    let closed = false
    const entered = new Promise((resolve) => {
      started = resolve
    })
    const gate = new Promise((resolve) => {
      release = resolve
    })
    adapter.mailboxSync.getRepo = async () => ({
      ...snapshot,
      records: (async function* () {
        try {
          yield snapshot.records[0]
          started()
          await gate
        } finally {
          closed = true
        }
      })(),
    })
    const controller = new AbortController()
    const iterator = client.watchMailbox({ signal: controller.signal })
    assert.equal((await iterator.next()).done, false)
    const next = iterator.next()
    await entered
    controller.abort()
    assert.equal((await next).done, true)
    release()
    await new Promise((resolve) => setImmediate(resolve))
    assert(closed)
    assert.equal(adapter.mailboxSync.listeners.size, 0)
  },
)

test(
  'cancellation while persisting progress stops the watcher and releases its worker',
  { timeout: 2000 },
  async () => {
    const adapter = new SyncAdapter(bob)
    const progress = new ProgressMemory()
    const client = clientFor(adapter, bob, { mailboxProgress: progress })
    let reached
    let release
    const saving = new Promise((resolve) => {
      reached = resolve
    })
    const gate = new Promise((resolve) => {
      release = resolve
    })
    progress.beforeSave = async () => {
      reached()
      await gate
    }

    const controller = new AbortController()
    const iterator = client.watchMailbox({ signal: controller.signal })
    const next = iterator.next()
    await saving
    controller.abort()
    assert.equal((await next).done, true)
    release()
    await new Promise((resolve) => setImmediate(resolve))
    progress.beforeSave = undefined
    await client.syncMailbox()
  },
)
