import assert from 'node:assert/strict'
import { test } from 'node:test'
import { prepare, publish, RpcError } from '../../src/client.ts'
import { fixture } from '../support.ts'

test(
  'credentials: natural expiry interrupts pagination and renewed credentials recover from the baseline',
  {
    timeout: 660_000,
    skip:
      process.env.ATMAIL_TEST_EXPIRY !== '1'
        ? 'Run with ATMAIL_TEST_EXPIRY=1; uses the real ten-minute credential lifetime.'
        : false,
  },
  async (t) => {
    const f = await fixture()
    const first = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, first.delivery)
    const baseline = await f.credential.snapshot(f.sender.did)
    const original = baseline.records.map((r) => r.cid.toString())
    for (let i = 0; i < 3; i++) {
      await publish(
        f.sender,
        (await prepare(f.sender, f.recipient, f.mailbox, 'expiry page ' + i))
          .delivery,
      )
    }
    const { exp } = JSON.parse(
      Buffer.from(f.credential.token.split('.')[1], 'base64url').toString(),
    ) as { exp: number }
    assert(Number.isSafeInteger(exp))
    t.diagnostic(
      'Waiting for an actual PDS-issued credential to expire, including the five-second clock tolerance.',
    )
    let reachedPage = 0
    await assert.rejects(
      f.credential.delta(f.sender.did, baseline, async (page) => {
        reachedPage = page
        if (page === 1) {
          while (Date.now() < exp * 1000 + 6000) {
            await new Promise((resolve) => setTimeout(resolve, 1000))
          }
        }
      }),
      (error: unknown) =>
        error instanceof RpcError && error.status >= 400 && error.status < 500,
    )
    assert.equal(reachedPage, 1)
    assert.deepEqual(
      baseline.records.map((r) => r.cid.toString()),
      original,
    )
    const fresh = await f.recipient.authorize(f.mailbox)
    assert.notEqual(fresh.token, f.credential.token)
    const delta = await fresh.delta(f.sender.did, baseline)
    assert.equal(delta.operations.length, 3)
    const snapshot = await fresh.snapshot(f.sender.did)
    assert.equal(snapshot.records.length, 4)
    assert.equal(delta.commit.rev, snapshot.commit.rev)
  },
)
