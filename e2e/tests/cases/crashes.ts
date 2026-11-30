import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fork } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { readFile, writeFile, rm } from 'node:fs/promises'
import {
  control,
  prepare,
  publish,
  retainOnce,
  RpcError,
} from '../../src/client.ts'
import type { Fault } from '../../src/faults.ts'
import { fixture, retainedRecords, restart, type Trace } from '../support.ts'
import { waitForGate } from './races.ts'

for (const afterCommit of [false, true]) {
  test(
    `crash boundary: SIGKILL recipient PDS ${afterCommit ? 'after' : 'before'} retention commit`,
    { timeout: 90_000 },
    async () => {
      const f = await fixture()
      const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
      await publish(f.sender, delivery)
      await control('faults', [
        {
          id: 'crash-retention',
          target: 'pds-b.test',
          source: 'client-a',
          path: '/xrpc/com.atproto.space.applyWrites',
          action: afterCommit ? 'hold-response' : 'hold-request',
          remaining: 1,
        },
      ] satisfies Fault[])
      const pending = retainOnce(
        f.recipient,
        f.credential,
        f.sender,
        delivery,
        f.store,
      ).catch((error) => error)
      await waitForGate('crash-retention')
      await restart('pds-b', 'crash')
      await control('release', { id: 'crash-retention', forward: false })
      assert((await pending) instanceof Error)
      const records = await retainedRecords(f)
      assert.equal(records.length, afterCommit ? 2 : 0)
      if (!afterCommit) {
        await retainOnce(f.recipient, f.credential, f.sender, delivery, f.store)
        assert.equal((await retainedRecords(f)).length, 2)
      }
      const writes = (await control<Trace[]>('traces')).filter(
        (t) => t.path === '/xrpc/com.atproto.space.applyWrites',
      )
      assert.equal(writes.filter((t) => t.forwarded).length, 1)
      assert.equal(writes.find((t) => t.forwarded)?.status, 200)
    },
  )

  test(
    `crash boundary: SIGKILL sending client ${afterCommit ? 'after' : 'before'} publication commit`,
    { timeout: 60_000 },
    async () => {
      const f = await fixture()
      const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
      const checkpoint = '/tmp/send-' + randomUUID() + '.json'
      await writeFile(
        checkpoint,
        JSON.stringify({ delivery, published: false }),
        { mode: 0o600 },
      )
      await control('faults', [
        {
          id: 'crash-client',
          target: 'pds-a.test',
          source: 'sender',
          path: '/xrpc/com.atproto.space.createRecord',
          action: afterCommit ? 'hold-response' : 'hold-request',
          remaining: 1,
        },
      ] satisfies Fault[])
      const child = fork(
        fileURLToPath(new URL('../worker.ts', import.meta.url)),
        { execArgv: [], stdio: ['ignore', 'ignore', 'ignore', 'ipc'] },
      )
      const exited = new Promise<NodeJS.Signals | null>((resolve) =>
        child.once('exit', (_code, signal) => resolve(signal)),
      )
      child.send({ actor: f.sender, checkpoint })
      try {
        await waitForGate('crash-client')
        child.kill('SIGKILL')
        assert.equal(await exited, 'SIGKILL')
        await control('release', { id: 'crash-client', forward: false })
        const saved = JSON.parse(await readFile(checkpoint, 'utf8')) as {
          delivery: typeof delivery
          published: boolean
        }
        assert.equal(saved.published, false)
        assert.deepEqual(saved.delivery, delivery)
        const resumed = await f.sender.device('resumed-sender')
        const read = () =>
          resumed.call<{ cid: string }>('com.atproto.space.getRecord', {
            space: f.mailbox,
            repo: resumed.did,
            collection: 'network.atmail.delivery',
            rkey: delivery.recordKey,
          })
        if (afterCommit) {
          assert.equal((await read()).cid, delivery.cid)
        } else {
          await assert.rejects(
            read(),
            (e: unknown) =>
              e instanceof RpcError && e.error === 'RecordNotFound',
          )
          await publish(resumed, saved.delivery)
        }
        assert.equal(
          (await f.credential.snapshot(f.sender.did)).records.length,
          1,
        )
        const writes = (await control<Trace[]>('traces')).filter(
          (t) => t.path === '/xrpc/com.atproto.space.createRecord',
        )
        assert.equal(writes.filter((t) => t.forwarded).length, 1)
      } finally {
        if (child.exitCode === null && child.signalCode === null) {
          child.kill('SIGKILL')
        }
        await exited
        await rm(checkpoint, { force: true })
      }
    },
  )
}
