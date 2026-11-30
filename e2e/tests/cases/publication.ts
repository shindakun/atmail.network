import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  createDraft,
  finalizeDraft,
  prepareSend,
  ceilings,
  recordCid,
  type Envelope,
} from '@atmail/sdk'
import {
  control,
  createActor,
  prepare,
  publish,
  RpcError,
  toJson,
} from '../../src/client.ts'
import type { Fault } from '../../src/faults.ts'
import { fixture, type Trace } from '../support.ts'

const createPath = '/xrpc/com.atproto.space.createRecord'

// These exercise reconciliation through real reads. They do not supply a
// production SDK adapter or invent a distributed send coordinator.
test(
  'publication: a request lost before commit retries the same identity once absence is confirmed',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await control('faults', [
      {
        id: 'lost-before-commit',
        source: 'sender',
        target: 'pds-a.test',
        path: createPath,
        action: 'drop-request',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(publish(f.sender, delivery))
    await assert.rejects(
      f.sender.call('com.atproto.space.getRecord', {
        space: f.mailbox,
        repo: f.sender.did,
        collection: 'network.atmail.delivery',
        rkey: delivery.recordKey,
      }),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'RecordNotFound',
    )

    const recovered = await f.sender.device('resumed-sender')
    await publish(recovered, delivery)
    const snapshot = await f.credential.snapshot(f.sender.did)
    assert.equal(snapshot.records.length, 1)
    assert.equal(snapshot.records[0].cid.toString(), delivery.cid)
    const writes = (await control<Trace[]>('traces')).filter(
      (t) => t.path === createPath,
    )
    assert.equal(writes.length, 2)
    assert.equal(writes[0].fault, 'lost-before-commit')
    assert.equal(writes[0].forwarded, false)
    assert.equal(writes[1].status, 200)
  },
)

test(
  'publication: exact and conflicting create replays cannot replace an existing delivery',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    const before = await f.credential.snapshot(f.sender.did)
    const isCollision = (error: unknown) =>
      error instanceof RpcError && error.error === 'RecordAlreadyExists'
    await assert.rejects(publish(f.sender, delivery), isCollision)

    const conflicting = structuredClone(delivery)
    const envelope = conflicting.value.envelope as Envelope
    envelope.contents.subject = 'Changed content at the same record key'
    conflicting.value.envelopeCid = { $link: await recordCid(envelope) }
    conflicting.cid = await recordCid(conflicting.value)
    assert.notEqual(conflicting.cid, delivery.cid)
    await assert.rejects(publish(f.sender, conflicting), isCollision)
    const after = await f.credential.snapshot(f.sender.did)
    assert.equal(after.commit.rev, before.commit.rev)
    assert.equal(after.records.length, 1)
    assert.deepEqual(toJson(after.records[0]), delivery.value)
  },
)

test(
  'publication: partial three-host fan-out resumes only the failed recipient after a client restart',
  { timeout: 60_000 },
  async () => {
    const sender = await createActor('pds-a', 'sender')
    const left = await createActor('pds-b', 'client-a')
    const right = await createActor('pds-c', 'client-b')
    const leftMailbox = await left.createSpace('mailbox')
    const rightMailbox = await right.createSpace('mailbox')
    const message = await finalizeDraft(
      await createDraft({
        to: [left.did, right.did],
        text: 'Partial delivery',
      }),
      sender.did,
    )
    const plan = await prepareSend(message, [
      {
        did: left.did,
        mailbox: leftMailbox,
        version: 1,
        limits: { ...ceilings },
      },
      {
        did: right.did,
        mailbox: rightMailbox,
        version: 1,
        limits: { ...ceilings },
      },
    ])
    const [first, second] = plan.deliveries
    const leftCredential = await left.authorize(leftMailbox)
    const rightCredential = await right.authorize(rightMailbox)
    await publish(sender, first)
    const confirmed = await leftCredential.snapshot(sender.did)
    await control('faults', [
      {
        id: 'second-recipient-unavailable',
        source: 'sender',
        target: 'pds-a.test',
        path: createPath,
        action: 'status',
        status: 503,
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(
      publish(sender, second),
      (error: unknown) => error instanceof RpcError && error.status === 503,
    )
    await assert.rejects(
      sender.call('com.atproto.space.getRecord', {
        space: rightMailbox,
        repo: sender.did,
        collection: 'network.atmail.delivery',
        rkey: second.recordKey,
      }),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'RecordNotFound',
    )

    // The client owns this checkpoint; recovery reuses the exact prepared record.
    const pending = JSON.parse(JSON.stringify(second)) as typeof second
    await publish(await sender.device('resumed-sender'), pending)
    const retainedLeft = await leftCredential.snapshot(sender.did)
    const retainedRight = await rightCredential.snapshot(sender.did)
    assert.equal(retainedLeft.commit.rev, confirmed.commit.rev)
    assert.deepEqual(
      retainedLeft.records.map((r) => r.cid.toString()),
      [first.cid],
    )
    assert.deepEqual(
      retainedRight.records.map((r) => r.cid.toString()),
      [second.cid],
    )
    assert.equal(first.value.envelopeCid.$link, second.value.envelopeCid.$link)
    const writes = (await control<Trace[]>('traces')).filter(
      (t) => t.path === createPath,
    )
    assert.deepEqual(
      writes.map((t) => t.status),
      [200, 503, 200],
    )
    assert.equal(writes[1].forwarded, false)
    assert.equal(writes[2].source, 'resumed-sender')
  },
)

test(
  'synchronization: an interrupted delta restarts from its baseline and includes source cleanup',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const first = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'will be removed',
    )
    const second = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'will remain',
    )
    await publish(f.sender, first.delivery)
    await publish(f.sender, second.delivery)
    const baseline = await f.credential.snapshot(f.sender.did)
    const baselineCids = baseline.records.map((r) => r.cid.toString())
    const third = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'new delivery',
    )
    await publish(f.sender, third.delivery)
    await f.sender.call(
      'com.atproto.space.deleteRecord',
      {
        space: f.mailbox,
        repo: f.sender.did,
        collection: 'network.atmail.delivery',
        rkey: first.delivery.recordKey,
      },
      'POST',
    )
    await control('faults', [
      {
        id: 'interrupted-delta',
        source: 'client-a',
        target: 'pds-a.test',
        path: '/xrpc/com.atproto.space.listRepoOps',
        action: 'drop-response',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(f.credential.delta(f.sender.did, baseline))
    assert.deepEqual(
      baseline.records.map((r) => r.cid.toString()),
      baselineCids,
    )
    const delta = await f.credential.delta(f.sender.did, baseline)
    assert.equal(delta.operations.length, 2)
    assert(
      delta.operations.some(
        (op) => op.cid === null && op.prev === first.delivery.cid,
      ),
    )
    assert(
      delta.operations.some(
        (op) => op.cid === third.delivery.cid && op.prev === null,
      ),
    )
    const fresh = await f.credential.snapshot(f.sender.did)
    assert.equal(delta.commit.rev, fresh.commit.rev)
    assert.deepEqual(
      fresh.records.map((r) => r.cid.toString()).sort(),
      [second.delivery.cid, third.delivery.cid].sort(),
    )
    const fault = (await control<Trace[]>('traces')).find(
      (t) => t.fault === 'interrupted-delta',
    )
    assert.equal(fault?.status, 200)
    assert.equal(fault?.forwarded, true)
  },
)
