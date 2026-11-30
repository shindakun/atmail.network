import assert from 'node:assert/strict'
import { DeliveryNotFoundError } from '@atmail/sdk'
import { test } from 'node:test'
import {
  control,
  prepare,
  publish,
  retainOnce,
  RpcError,
  createActor,
} from '../../src/client.ts'
import type { Fault } from '../../src/faults.ts'
import { fixture, eventually, retainedRecords, type Trace } from '../support.ts'

export async function waitForGate(id: string) {
  await eventually(
    () => control<{ id: string; phase: string }[]>('pending'),
    (gates) => gates.some((g) => g.id === id),
  )
}

async function removeDelivery(
  f: Awaited<ReturnType<typeof fixture>>,
  rkey: string,
) {
  await f.sender.call(
    'com.atproto.space.deleteRecord',
    {
      space: f.mailbox,
      repo: f.sender.did,
      collection: 'network.atmail.delivery',
      rkey,
    },
    'POST',
  )
}

test(
  'cleanup race: removal after discovery does not create a partial pair or republish the source',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    assert.equal((await f.credential.snapshot(f.sender.did)).records.length, 1)
    await control('faults', [
      {
        id: 'before-record',
        target: 'pds-a.test',
        source: 'client-a',
        path: '/xrpc/com.atproto.space.getRecord',
        action: 'hold-request',
        remaining: 1,
      },
    ] satisfies Fault[])
    const result = retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    ).catch((error) => error)
    await waitForGate('before-record')
    await removeDelivery(f, delivery.recordKey)
    await control('release', { id: 'before-record' })
    const error = await result
    assert(error instanceof DeliveryNotFoundError)
    assert.deepEqual(await retainedRecords(f), [])
    const traces = await control<Trace[]>('traces')
    assert.equal(
      traces.filter((t) => t.path === '/xrpc/com.atproto.space.createRecord')
        .length,
      1,
    )
    assert.equal(
      traces.filter((t) => t.path === '/xrpc/com.atproto.space.applyWrites')
        .length,
      0,
    )
  },
)

test(
  'cleanup race: removal after envelope fetch but before blob fetch prevents incomplete retention',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery, blobs } = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'cleanup before blob',
      true,
    )
    await publish(f.sender, delivery, blobs)
    await control('faults', [
      {
        id: 'before-blob',
        target: 'pds-a.test',
        source: 'client-a',
        path: '/xrpc/com.atproto.space.getBlob',
        action: 'hold-request',
        remaining: 1,
      },
    ] satisfies Fault[])
    const result = retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    ).catch((error) => error)
    await waitForGate('before-blob')
    await removeDelivery(f, delivery.recordKey)
    await control('release', { id: 'before-blob' })
    const error = await result
    assert(error instanceof RpcError && error.error === 'BlobNotFound')
    assert.deepEqual(await retainedRecords(f), [])
  },
)

test(
  'pagination race: additions and removals between operation pages converge to the verified final digest',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const first = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, first.delivery)
    const baseline = await f.credential.snapshot(f.sender.did)
    const second = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, second.delivery)
    const third = await prepare(f.sender, f.recipient, f.mailbox)
    let injected = false
    const delta = await f.credential.delta(
      f.sender.did,
      baseline,
      async (page) => {
        if (page === 1) {
          await removeDelivery(f, first.delivery.recordKey)
          await publish(f.sender, third.delivery)
          injected = true
        }
      },
    )
    assert(injected)
    assert.equal(delta.operations.length, 3)
    const final = await f.credential.snapshot(f.sender.did)
    assert.equal(delta.commit.rev, final.commit.rev)
    assert.deepEqual(
      final.records.map((r) => r.cid.toString()).sort(),
      [second.delivery.cid, third.delivery.cid].sort(),
    )
  },
)

test(
  'pagination race: clearing history between pages forces full recovery without changing the baseline',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    await publish(
      f.sender,
      (await prepare(f.sender, f.recipient, f.mailbox)).delivery,
    )
    const baseline = await f.credential.snapshot(f.sender.did)
    const before = baseline.records.map((r) => r.cid.toString())
    for (let i = 0; i < 2; i++) {
      await publish(
        f.sender,
        (await prepare(f.sender, f.recipient, f.mailbox)).delivery,
      )
    }
    await assert.rejects(
      f.credential.delta(f.sender.did, baseline, async (page) => {
        if (page === 1) {
          await f.sender.call(
            'com.atproto.space.clearRecords',
            { space: f.mailbox, repo: f.sender.did },
            'POST',
          )
        }
      }),
      /digest mismatch/,
    )
    assert.deepEqual(
      baseline.records.map((r) => r.cid.toString()),
      before,
    )
    assert.equal((await f.credential.snapshot(f.sender.did)).records.length, 0)
  },
)

test(
  'pagination race: writer changes behind the cursor reappear at a newer space revision',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const third = await createActor('pds-c', 'sender-c')
    await publish(
      f.sender,
      (await prepare(f.sender, f.recipient, f.mailbox)).delivery,
    )
    await eventually(
      () => f.credential.writers(),
      (w) => w.some((r) => r.repo === f.sender.did),
    )
    const { response } = await f.credential.request(
      'com.atproto.space.listWriters',
      undefined,
      { limit: 1 },
    )
    const first = (await response.json()) as {
      cursor: string
      repos: { repo: string }[]
    }
    assert(first.cursor)
    await f.recipient.call(
      'com.atproto.space.removeWriter',
      { space: f.mailbox, repo: f.sender.did },
      'POST',
    )
    await publish(
      third,
      (await prepare(third, f.recipient, f.mailbox)).delivery,
    )
    const found = await eventually(
      async () => {
        const { response } = await f.credential.request(
          'com.atproto.space.listWriters',
          undefined,
          { cursor: first.cursor, limit: 100 },
        )
        return (await response.json()) as {
          repos: { repo: string; $type: string }[]
        }
      },
      (page) =>
        page.repos.some((r) => r.repo === third.did) &&
        page.repos.some(
          (r) => r.repo === f.sender.did && r.$type.endsWith('#repoRemoved'),
        ),
    )
    assert(found.repos.some((r) => r.repo === third.did))
  },
)
