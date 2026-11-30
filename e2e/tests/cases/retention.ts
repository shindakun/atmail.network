import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  AtmailError,
  inspectDelivery,
  recordCid,
  type MailPair,
} from '@atmail/sdk'
import {
  control,
  prepare,
  publish,
  retainOnce,
  retainRawOnce,
  RpcError,
  toJson,
} from '../../src/client.ts'
import type { Fault } from '../../src/faults.ts'
import { fixture, retainedRecords, restart, type Trace } from '../support.ts'

const applyPath = '/xrpc/com.atproto.space.applyWrites'

async function assertPair(
  f: Awaited<ReturnType<typeof fixture>>,
  pair: MailPair,
) {
  const records = await retainedRecords(f)
  assert.equal(records.length, 2)
  for (const value of [pair.mail, pair.state]) {
    const record = records.find((record) => record.collection === value.$type)
    assert(record)
    assert.equal(record.cid.toString(), await recordCid(value))
    assert.deepEqual(toJson(record), value)
  }
}

test(
  'retention: competing devices create exactly one complete pair and cannot overwrite the winner',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const second = await f.recipient.device('client-b')
    const secondCredential = await second.authorize(f.mailbox)
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    const results = await Promise.allSettled([
      retainRawOnce(f.recipient, f.credential, f.sender, delivery, f.store),
      retainRawOnce(second, secondCredential, f.sender, delivery, f.store),
    ])
    const successes = results.filter((result) => result.status === 'fulfilled')
    const failures = results.filter((result) => result.status === 'rejected')
    assert.equal(successes.length, 1)
    assert.equal(failures.length, 1)
    assert(failures[0].reason instanceof RpcError)
    assert.equal(failures[0].reason.error, 'RecordAlreadyExists')
    const winner = successes[0].value
    await assertPair(f, winner)
    const writes = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    )
    assert.deepEqual(writes.map((t) => t.status).sort(), [200, 400])
    assert.deepEqual(
      new Set(writes.map((t) => t.source)),
      new Set(['client-a', 'client-b']),
    )

    await assert.rejects(
      retainRawOnce(second, secondCredential, f.sender, delivery, f.store),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'RecordAlreadyExists',
    )
    await assertPair(f, winner)
  },
)

test(
  'retention: a collision on the second batch operation rolls back the first',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    const pair = await inspectDelivery(
      await f.credential.record(f.sender.did, delivery.recordKey),
      {
        ownerDid: f.recipient.did,
        mailbox: f.mailbox,
      },
    )
    const state = { ...pair.state, read: true, labels: ['archive'] }
    // Deliberately seed a collision through the real API. Mail is first in the
    // subsequent applyWrites batch, so a non-atomic server would leave an orphan.
    await f.recipient.call(
      'com.atproto.space.createRecord',
      {
        space: f.store,
        repo: f.recipient.did,
        collection: state.$type,
        rkey: pair.recordKey,
        record: state,
        validate: false,
      },
      'POST',
    )
    await assert.rejects(
      retainRawOnce(f.recipient, f.credential, f.sender, delivery, f.store),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'RecordAlreadyExists',
    )
    const records = await retainedRecords(f)
    assert.equal(records.length, 1)
    assert.equal(records[0].collection, 'network.atmail.state')
    assert.deepEqual(toJson(records[0]), state)
    assert.equal(records[0].cid.toString(), await recordCid(state))
    const batch = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    )
    assert.equal(batch.length, 1)
    assert.equal(batch[0].forwarded, true)
    assert.equal(batch[0].status, 400)
  },
)

test(
  'retention: a lost commit response reconciles both records after recipient restart without rewriting',
  { timeout: 90_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    await control('faults', [
      {
        id: 'lost-retention-response',
        source: 'client-a',
        target: 'pds-b.test',
        path: applyPath,
        action: 'drop-response',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(
      retainOnce(f.recipient, f.credential, f.sender, delivery, f.store),
    )
    const committed = await retainedRecords(f)
    assert.equal(committed.length, 2)
    const mail = committed.find(
      (record) => record.collection === 'network.atmail.mail',
    )!
    const decoded = toJson(mail) as {
      envelope: unknown
      envelopeCid: { $link: string }
    }
    assert.deepEqual(decoded.envelope, delivery.value.envelope)
    assert.equal(decoded.envelopeCid.$link, delivery.value.envelopeCid.$link)

    await restart('pds-b')
    const freshClient = await f.recipient.device('restarted-client')
    const recovered = await retainedRecords({ ...f, recipient: freshClient })
    assert.deepEqual(
      recovered.map((r) => [r.collection, r.cid.toString()]),
      committed.map((r) => [r.collection, r.cid.toString()]),
    )
    const batches = (await control<Trace[]>('traces')).filter(
      (t) => t.path === applyPath,
    )
    assert.equal(batches.length, 1)
    assert.equal(batches[0].status, 200)
    assert.equal(batches[0].fault, 'lost-retention-response')
  },
)

test(
  'retention: corrupt attachment bytes cannot commit mail or state and a clean retry succeeds',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery, blobs } = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'corrupt blob',
      true,
    )
    await publish(f.sender, delivery, blobs)
    await control('faults', [
      {
        id: 'corrupt-attachment',
        source: 'client-a',
        target: 'pds-a.test',
        path: '/xrpc/com.atproto.space.getBlob',
        action: 'corrupt',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(
      retainOnce(f.recipient, f.credential, f.sender, delivery, f.store),
      (error: unknown) =>
        error instanceof AtmailError && error.code === 'BlobCidMismatch',
    )
    assert.deepEqual(await retainedRecords(f), [])
    const traces = await control<Trace[]>('traces')
    assert.equal(traces.filter((t) => t.path === applyPath).length, 0)
    assert.equal(
      traces.find((t) => t.fault === 'corrupt-attachment')?.status,
      200,
    )
    const pair = await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    )
    await assertPair(f, pair)
  },
)

test(
  'retention: a failed recipient blob upload leaves no partial pair and retries without republishing',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery, blobs } = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'failed upload',
      true,
    )
    await publish(f.sender, delivery, blobs)
    await control('faults', [
      {
        id: 'recipient-upload-unavailable',
        source: 'client-a',
        target: 'pds-b.test',
        path: '/xrpc/com.atproto.repo.uploadBlob',
        action: 'status',
        status: 503,
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(
      retainOnce(f.recipient, f.credential, f.sender, delivery, f.store),
      (error: unknown) => error instanceof RpcError && error.status === 503,
    )
    assert.deepEqual(await retainedRecords(f), [])
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.path === applyPath)
        .length,
      0,
    )
    const pair = await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    )
    await assertPair(f, pair)
    const traces = await control<Trace[]>('traces')
    assert.equal(
      traces.filter((t) => t.path === '/xrpc/com.atproto.space.createRecord')
        .length,
      1,
    )
    assert.equal(traces.filter((t) => t.path === applyPath).length, 1)
    assert.equal(
      traces.find((t) => t.fault === 'recipient-upload-unavailable')?.forwarded,
      false,
    )
  },
)
