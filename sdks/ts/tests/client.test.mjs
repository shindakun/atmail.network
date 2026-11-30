import { AtmailClientCore as AtmailClient } from '../dist/internal/client.js'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SendError, WriteConflictError, recordCid } from '../dist/index.js'
import { MemoryAdapter } from './support/memory-adapter.mjs'

const alice = 'did:example:alice'
const bob = 'did:example:bob'
const carol = 'did:example:carol'
const options = (adapter, did, extra = {}) => ({
  did,
  adapter,
  mailbox: `at:space/${did}/network.atmail.mailbox/self`,
  store: `at:space/${did}/network.atmail.store/self`,
  ...extra,
})
const attachment = {
  name: 'notes.txt',
  mimeType: 'text/plain',
  bytes: new TextEncoder().encode('notes'),
}
const publications = (adapter) =>
  adapter.events.filter((event) => event[0] === 'publish')
const commits = (adapter) =>
  adapter.events.filter((event) => event[0] === 'commit')

async function interrupted(promise) {
  try {
    await promise
    assert.fail('Expected SendError')
  } catch (error) {
    assert(error instanceof SendError)

    return error
  }
}

test('one send resolves aliases, hides Bcc, publishes first, then retains an outgoing copy', async () => {
  const adapter = new MemoryAdapter()
  const checkpoints = []
  const client = new AtmailClient(
    options(adapter, alice, {
      saveCheckpoint: async (checkpoint) => {
        checkpoints.push(checkpoint)
        adapter.events.push(['checkpoint'])
      },
    }),
  )
  const result = await client.send({
    to: ['bob.test'],
    cc: [bob],
    bcc: [carol],
    subject: 'Hello',
    text: '**Hello**',
    attachments: [attachment],
  })
  assert.equal(result.status, 'sent')
  assert.equal(publications(adapter).length, 2)
  const firstWrite = adapter.events.findIndex((event) => event[0] === 'publish')
  assert(
    adapter.events
      .slice(0, firstWrite)
      .some((event) => event[0] === 'checkpoint'),
  )
  const firstCommit = adapter.events.findIndex((event) => event[0] === 'commit')
  assert(
    adapter.events
      .slice(0, firstCommit)
      .filter((event) => event[0] === 'publish').length === 2,
  )

  for (const delivery of adapter.deliveries.values()) {
    assert(!JSON.stringify(delivery.value).includes(carol))
    assert.deepEqual(delivery.value.envelope.contents.cc, [])
  }

  const mail = await client.getMail(result.recordKey)
  assert.equal(mail.state.placement, 'outbox')
  assert.deepEqual(mail.mail.recipients, [
    { did: bob, role: 'to' },
    { did: carol, role: 'bcc' },
  ])
  assert.equal(checkpoints.at(-1).result.status, 'sent')
  const roundTrip = structuredClone(checkpoints.at(-1))
  assert.deepEqual(await client.resumeSend(roundTrip), result)
  assert.equal(publications(adapter).length, 2)
})

test('partial failure resumes only the remaining publication across client restarts', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  adapter.beforePublish = async (delivery) => {
    if (delivery.recipient.did === carol) {
      throw new Error('offline')
    }
  }

  const error = await interrupted(
    client.send({ to: [bob, carol], text: 'hello' }),
  )
  assert.equal(error.checkpoint.publications.length, 1)
  assert.equal(commits(adapter).length, 0)
  const originalIds = error.checkpoint.prepared.deliveries.map(
    (delivery) => delivery.uri,
  )
  adapter.beforePublish = undefined
  const restarted = new AtmailClient(options(adapter, alice))
  const result = await restarted.resumeSend(structuredClone(error.checkpoint))
  assert.equal(result.status, 'sent')
  assert.deepEqual([...adapter.deliveries.keys()], originalIds)
  assert.equal(
    publications(adapter).filter((event) => event[1] === originalIds[0]).length,
    1,
  )
})

test('an ambiguous publication uses its original identity and adapter reconciliation', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  adapter.afterPublish = async () => {
    throw new Error('response lost')
  }

  const error = await interrupted(client.send({ to: [bob] }))
  assert.equal(error.checkpoint.publications.length, 0)
  assert.equal(adapter.deliveries.size, 1)
  adapter.afterPublish = undefined
  await client.resumeSend(error.checkpoint)
  assert.equal(adapter.deliveries.size, 1)
  assert.equal(publications(adapter)[0][1], publications(adapter)[1][1])
})

test('copy-save recovery does not republish and preserves subsequent organization', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  adapter.afterCommit = async (plan) => {
    if (plan.suppression?.remember === 'retained') {
      throw new Error('response lost')
    }
  }

  const error = await interrupted(client.send({ to: [bob] }))
  assert(error.checkpoint.copySaveAttempted)
  adapter.afterCommit = undefined
  const mail = await client.getMail(error.checkpoint.prepared.recordKey)
  await mail.archive()
  await client.resumeSend(error.checkpoint)
  assert.equal(publications(adapter).length, 1)
  assert.deepEqual((await client.getMail(mail.recordKey)).state.labels, [
    'archive',
  ])
})

test('uncertain absent copy stops; deleted copy stays deleted; definite conflicts can resume', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  adapter.beforeCommit = async () => {
    throw new Error('unknown outcome')
  }

  const error = await interrupted(client.send({ to: [bob] }))
  adapter.beforeCommit = undefined
  const retry = await interrupted(client.resumeSend(error.checkpoint))
  assert.equal(retry.cause.code, 'UncertainCopySave')
  assert.equal(publications(adapter).length, 1)
  adapter.suppression.set(
    `${options(adapter, alice).store}/${error.checkpoint.prepared.recordKey}`,
    'deleted',
  )
  assert.equal((await client.resumeSend(error.checkpoint)).status, 'suppressed')

  adapter.beforeCommit = async () => {
    throw new WriteConflictError()
  }

  const conflict = await interrupted(client.send({ to: [bob] }))
  assert.equal(conflict.checkpoint.copySaveAttempted, false)
  adapter.beforeCommit = undefined
  assert.equal((await client.resumeSend(conflict.checkpoint)).status, 'sent')
})

test('checkpoint persistence failure prevents publication and remains resumable', async () => {
  const adapter = new MemoryAdapter()
  let fail = true
  const client = new AtmailClient(
    options(adapter, alice, {
      saveCheckpoint: async () => {
        if (fail) {
          throw new Error('disk full')
        }
      },
    }),
  )
  const error = await interrupted(client.send({ to: [bob] }))
  assert.equal(publications(adapter).length, 0)
  fail = false
  await client.resumeSend(error.checkpoint)
  assert.equal(publications(adapter).length, 1)
})

test('checkpoint or blob tampering is rejected before publication', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(
    options(adapter, alice, {
      saveCheckpoint: async () => {
        throw new Error('stop')
      },
    }),
  )
  const error = await interrupted(
    client.send({ to: [bob], attachments: [attachment] }),
  )
  const normal = new AtmailClient(options(adapter, alice))
  const changed = structuredClone(error.checkpoint)
  changed.prepared.deliveries[0].value.createdAt = '2026-11-01T00:00:00Z'
  await assert.rejects(normal.resumeSend(changed), {
    code: 'DeliveryCidMismatch',
  })
  const corrupt = structuredClone(error.checkpoint)
  corrupt.blobs[0].bytes[0] ^= 1
  await assert.rejects(normal.resumeSend(corrupt), { code: 'BlobCidMismatch' })
  await assert.rejects(
    new AtmailClient(options(adapter, bob)).resumeSend(error.checkpoint),
    { code: 'CheckpointStoreMismatch' },
  )
  assert.equal(publications(adapter).length, 0)
})

test('receive verifies, retains, deduplicates before downloads, and respects deletion', async () => {
  const adapter = new MemoryAdapter()
  const sender = new AtmailClient(options(adapter, alice))
  const client = new AtmailClient(options(adapter, bob))
  await sender.send({ to: [bob], attachments: [attachment] })
  const uri = [...adapter.deliveries.keys()][0]
  const result = await client.receive(uri)
  assert.equal(result.status, 'received')
  assert.equal(result.mail.state.read, false)
  assert.equal(result.mail.state.placement, 'inbox')
  assert.equal(
    adapter.events.filter((event) => event[0] === 'readBlob').length,
    1,
  )
  await result.mail.archive()
  const duplicate = await client.receive(uri)
  assert.equal(duplicate.status, 'duplicate')
  assert.deepEqual(duplicate.mail.state.labels, ['archive'])
  assert.equal(
    adapter.events.filter((event) => event[0] === 'readBlob').length,
    1,
  )
  await result.mail.delete()
  assert.deepEqual(await client.receive(uri), { status: 'alreadyDeleted' })
  assert.equal(
    adapter.events.filter((event) => event[0] === 'readBlob').length,
    1,
  )
  assert.equal(await client.getMail(result.mail.recordKey), null)
})

test('mail actions preserve unrelated fields and use the observed CID without rebasing', async () => {
  const adapter = new MemoryAdapter()
  const sender = new AtmailClient(options(adapter, alice))
  const client = new AtmailClient(options(adapter, bob))
  await sender.send({ to: [bob] })
  const { mail } = await client.receive([...adapter.deliveries.keys()][0])
  const stale = await client.getMail(mail.recordKey)
  await mail.markRead()
  await assert.rejects(stale.archive(), WriteConflictError)
  assert.equal(stale.state.read, false)
  assert.equal(mail.state.read, true)
  await mail.archive()
  await mail.trash()
  await mail.restore()
  await mail.screen()
  await mail.setNotes('keep')
  assert.deepEqual(mail.state.labels, ['archive', 'screen'])
  assert.equal(mail.state.notes, 'keep')
  await mail.unscreen()
  await mail.unarchive()
  await mail.markUnread()
  assert.deepEqual(mail.state.labels, [])
  assert.equal(mail.state.read, false)
  await assert.rejects(mail.delete({ scheduled: true }), { code: 'NotTrashed' })
  await mail.trash()
  await mail.delete({ scheduled: true })
  await assert.rejects(mail.markRead(), { code: 'MailDeleted' })
})

test('self-import during publication stays in inbox when the sent copy is saved', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  adapter.afterPublish = async (delivery) => {
    const incoming = await client.receive(delivery.uri, { labels: ['screen'] })
    await incoming.mail.setNotes('review')
  }

  const sent = await client.send({ to: [alice] })
  const mail = await client.getMail(sent.recordKey)
  assert.equal(mail.state.placement, 'inbox')
  assert.deepEqual(mail.state.labels, ['screen'])
  assert.equal(mail.state.notes, 'review')
  assert(mail.state.sentAt)
  assert(mail.mail.received)
  assert.equal(mail.mail.recipients[0].did, alice)
})

test('draft and label resources hide record plumbing while preserving CAS semantics', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  const draft = await client.drafts.create({
    to: ['bob.test'],
    text: 'draft',
    attachments: [attachment],
  })
  const original = draft.value
  const stale = await client.drafts.get(draft.recordKey)
  await draft.update({ subject: 'Revised' })
  assert.deepEqual(draft.value.attachments, original.attachments)
  assert.equal(draft.value.createdAt, original.createdAt)
  assert.equal(
    adapter.events.filter((event) => event[0] === 'readBlob').length,
    0,
  )
  await assert.rejects(stale.update({ text: 'stale' }), WriteConflictError)
  const sent = await draft.send()
  assert.equal(sent.status, 'sent')
  assert(
    await client.drafts.get(draft.recordKey),
    'sending does not decide draft cleanup',
  )
  await draft.delete()
  assert.equal(await client.drafts.get(draft.recordKey), null)

  const label = await client.labels.create('Work', '#123abc')
  const id = label.id
  await label.rename('Team')
  await label.setColor(null)
  assert.equal(label.id, id)
  assert.equal((await client.labels.get(id)).name, 'Team')
  const mail = await client.getMail(sent.recordKey)
  await mail.addLabel(id)
  await label.delete()
  assert.equal(await client.labels.get(id), null)
  assert.deepEqual(
    mail.state.labels,
    [id],
    'deleting a label leaves memberships intact',
  )
  assert.notEqual((await client.labels.create('Team')).id, id)
})

test('getMail rejects provider snapshots with a wrong CID or identity', async () => {
  const adapter = new MemoryAdapter()
  const client = new AtmailClient(options(adapter, alice))
  const sent = await client.send({ to: [bob] })
  const entry = [...adapter.records.values()].find(
    (record) => record.value.$type === 'network.atmail.state',
  )
  entry.value.read = false
  await assert.rejects(client.getMail(sent.recordKey), {
    code: 'SnapshotCidMismatch',
  })
  entry.cid = await recordCid(entry.value)
  assert.equal((await client.getMail(sent.recordKey)).state.read, false)
})

test('failure saving the pre-commit checkpoint does not turn a known unattempted save into uncertainty', async () => {
  const adapter = new MemoryAdapter()
  let fail = true
  const client = new AtmailClient(
    options(adapter, alice, {
      saveCheckpoint: async (checkpoint) => {
        if (fail && checkpoint.copySaveAttempted) {
          fail = false
          throw new Error('disk full before commit')
        }
      },
    }),
  )
  const error = await interrupted(client.send({ to: [bob] }))
  assert.equal(error.checkpoint.copySaveAttempted, false)
  assert.equal(commits(adapter).length, 0)
  assert.equal((await client.resumeSend(error.checkpoint)).status, 'sent')
  assert.equal(publications(adapter).length, 1)
})

test('a final-checkpoint failure can resume without touching publication or a deleted copy', async () => {
  const adapter = new MemoryAdapter()
  let fail = true
  const client = new AtmailClient(
    options(adapter, alice, {
      saveCheckpoint: async (checkpoint) => {
        if (fail && checkpoint.result) {
          fail = false
          throw new Error('final checkpoint lost')
        }
      },
    }),
  )
  const error = await interrupted(client.send({ to: [bob] }))
  const mail = await client.getMail(error.checkpoint.prepared.recordKey)
  await mail.delete()
  const count = commits(adapter).length
  assert.equal((await client.resumeSend(error.checkpoint)).status, 'sent')
  assert.equal(publications(adapter).length, 1)
  assert.equal(commits(adapter).length, count)
  assert.equal(await client.getMail(mail.recordKey), null)
})

test('one client rejects overlapping workers for the same prepared send', async () => {
  const adapter = new MemoryAdapter()
  let checkpoint
  let release
  let started
  const gate = new Promise((resolve) => {
    release = resolve
  })
  const publishing = new Promise((resolve) => {
    started = resolve
  })
  const client = new AtmailClient(
    options(adapter, alice, {
      saveCheckpoint: async (value) => {
        checkpoint = value
      },
    }),
  )
  adapter.beforePublish = async () => {
    started()
    await gate
  }

  const pending = client.send({ to: [bob] })
  await publishing
  await assert.rejects(client.resumeSend(checkpoint), {
    code: 'SendInProgress',
  })
  release()
  assert.equal((await pending).status, 'sent')
  assert.equal(publications(adapter).length, 1)
})
