import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createDraft, finalizeDraft, prepareSend, ceilings } from '@atmail/sdk'
import {
  control,
  prepare,
  publish,
  retainOnce,
  RpcError,
} from '../../src/client.ts'
import { ResponseLimitError } from '../../src/body.ts'
import type { Fault } from '../../src/faults.ts'
import { fixture, retainedRecords, eventually, type Trace } from '../support.ts'

const blobPath = '/xrpc/com.atproto.space.getBlob'
const applyPath = '/xrpc/com.atproto.space.applyWrites'

for (const action of ['truncate', 'stall-body', 'oversize'] as const) {
  for (const withoutLength of action === 'oversize' ? [false, true] : [false]) {
    test(
      `transfer bounds: ${action}${withoutLength ? ' without Content-Length' : ''} cannot retain partial mail`,
      { timeout: 60_000 },
      async () => {
        const f = await fixture()
        const { delivery, blobs } = await prepare(
          f.sender,
          f.recipient,
          f.mailbox,
          'bounded transfer',
          true,
        )
        await publish(f.sender, delivery, blobs)
        await control('faults', [
          {
            id: 'bad-transfer',
            source: 'client-a',
            target: 'pds-a.test',
            path: blobPath,
            action,
            remaining: 1,
            delayMs: 5000,
            withoutLength,
          },
        ] satisfies Fault[])
        f.credential.timeoutMs = 1000
        const started = Date.now()
        await assert.rejects(
          retainOnce(f.recipient, f.credential, f.sender, delivery, f.store),
          (e: unknown) => {
            if (action === 'oversize') {
              return (
                e instanceof ResponseLimitError &&
                e.bytesRead <= blobs[0].blob.size
              )
            }
            return e instanceof Error && !(e instanceof RpcError)
          },
        )
        assert(
          Date.now() - started < 4000,
          'The client must terminate the transfer within its deadline',
        )
        assert.deepEqual(await retainedRecords(f), [])
        const traces = await eventually(
          () => control<Trace[]>('traces'),
          (ts) => ts.some((t) => t.fault === 'bad-transfer'),
        )
        assert.equal(
          traces.find((t) => t.fault === 'bad-transfer')?.status,
          200,
        )
        assert.equal(traces.filter((t) => t.path === applyPath).length, 0)
        f.credential.timeoutMs = 15_000
        await retainOnce(f.recipient, f.credential, f.sender, delivery, f.store)
        assert.equal((await retainedRecords(f)).length, 2)
      },
    )
  }
}

for (const status of [429, 503]) {
  test(
    `transfer bounds: ${status} uses a bounded client retry policy without partial retention`,
    { timeout: 60_000 },
    async () => {
      const f = await fixture()
      const { delivery, blobs } = await prepare(
        f.sender,
        f.recipient,
        f.mailbox,
        'retry budget',
        true,
      )
      await publish(f.sender, delivery, blobs)
      await control('faults', [
        {
          id: 'throttled-blob',
          source: 'client-a',
          target: 'pds-a.test',
          path: blobPath,
          action: 'status',
          status,
          remaining: status === 429 ? 2 : undefined,
          retryAfter: status === 429 ? 1 : 0,
        },
      ] satisfies Fault[])
      const started = Date.now()
      let succeeded = false
      // A fixture client policy, not an Atmail-prescribed retry schedule.
      for (let attempt = 0; attempt < 3; attempt++) {
        try {
          await retainOnce(
            f.recipient,
            f.credential,
            f.sender,
            delivery,
            f.store,
          )
          succeeded = true
          break
        } catch (error) {
          assert(error instanceof RpcError && error.status === status)
          assert.deepEqual(await retainedRecords(f), [])
          if (attempt < 2) {
            await new Promise((resolve) =>
              setTimeout(resolve, error.retryAfterSeconds * 1000),
            )
          }
        }
      }
      assert.equal(succeeded, status === 429)
      if (status === 429) {
        assert(Date.now() - started >= 1900)
      }
      const reads = (await control<Trace[]>('traces')).filter(
        (t) => t.path === blobPath,
      )
      assert.equal(reads.length, 3)
      assert.deepEqual(
        reads.map((t) => t.status),
        status === 429 ? [429, 429, 200] : [503, 503, 503],
      )
      if (!succeeded) {
        await control('faults', [])
        await retainOnce(f.recipient, f.credential, f.sender, delivery, f.store)
      }
      assert.equal((await retainedRecords(f)).length, 2)
      assert.equal(
        (await control<Trace[]>('traces')).filter((t) => t.path === applyPath)
          .length,
        1,
      )
    },
  )
}

test(
  'transfer bounds: a multi-attachment import limits concurrent blob reads',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const draft = await createDraft({
      to: [f.recipient.did],
      text: 'three attachments',
      attachments: [0, 1, 2].map((n) => ({
        name: n + '.txt',
        mimeType: 'text/plain',
        bytes: new TextEncoder().encode('file ' + n),
      })),
    })
    const plan = await prepareSend(await finalizeDraft(draft, f.sender.did), [
      {
        did: f.recipient.did,
        mailbox: f.mailbox,
        version: 1,
        limits: { ...ceilings },
      },
    ])
    await publish(f.sender, plan.deliveries[0], draft.blobs)
    await control('faults', [
      {
        id: 'slow-blobs',
        source: 'client-a',
        target: 'pds-a.test',
        path: blobPath,
        action: 'delay',
        delayMs: 100,
      },
    ] satisfies Fault[])
    await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      plan.deliveries[0],
      f.store,
    )
    const peaks = await control<Record<string, number>>('metrics')
    assert.equal(peaks['client-a pds-a.test ' + blobPath], 1)
    assert.equal(
      (await control<Trace[]>('traces')).filter((t) => t.fault === 'slow-blobs')
        .length,
      3,
    )
    assert.equal((await retainedRecords(f)).length, 2)
  },
)
