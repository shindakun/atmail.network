import assert from 'node:assert/strict'
import { test } from 'node:test'
import { randomUUID } from 'node:crypto'
import {
  control,
  createActor,
  prepare,
  publish,
  rpc,
  RpcError,
} from '../../src/client.ts'
import { fixture, eventually } from '../support.ts'

test(
  'notification authenticity: wrong writer and audience cannot alter the authority writer set',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const attacker = await createActor('pds-c', 'attacker')
    const otherAuthority = await createActor('pds-b', 'other-authority')
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    const before = await eventually(
      () => f.credential.writers(),
      (w) => w.some((r) => r.repo === f.sender.did),
    )
    const snapshot = await f.credential.snapshot(f.sender.did)
    const body = {
      space: f.mailbox,
      repo: f.sender.did,
      repoRev: snapshot.commit.rev,
      data: { $bytes: Buffer.from(snapshot.commit.data).toString('base64') },
    }
    const method = 'com.atproto.space.notifyRepoUpdate'
    for (const [issuer, audience] of [
      [attacker, f.recipient.did],
      [f.sender, otherAuthority.did],
    ] as const) {
      const { token } = await issuer.call<{ token: string }>(
        'com.atproto.server.getServiceAuth',
        { aud: audience, lxm: method },
      )
      await assert.rejects(
        rpc(f.recipient.endpoint, method, body, {
          method: 'POST',
          headers: { authorization: 'Bearer ' + token },
        }),
        (e: unknown) => e instanceof RpcError && [401, 403].includes(e.status),
      )
      assert.deepEqual(await f.credential.writers(), before)
    }
  },
)

test(
  'notification authenticity: unknown callback tokens fail and forged hints cannot replace verified progress',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const credential = await f.recipient.authorize(f.mailbox, 'client-a.test')
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    const before = await credential.snapshot(f.sender.did)
    const method = 'com.atproto.space.notifySpaceUpdate'
    const hint = {
      space: f.mailbox,
      token: randomUUID(),
      update: {
        $type: 'com.atproto.space.defs#repoWrite',
        repo: f.sender.did,
        repoRev: 'zzzzzzzzzzzzz',
        spaceRev: 'zzzzzzzzzzzzz',
        data: { $bytes: '' },
      },
    }
    await assert.rejects(
      rpc('https://client-a.test', method, hint, { method: 'POST' }),
      (e: unknown) => e instanceof RpcError && e.status === 403,
    )
    // Even someone who knows the callback secret can only request a fresh read.
    await rpc(
      'https://client-a.test',
      method,
      { ...hint, token: credential.notificationToken },
      { method: 'POST' },
    )
    const notices =
      await control<
        { body: { token: string; update: { repoRev?: string } } }[]
      >('notifications')
    assert(
      notices.some(
        (n) =>
          n.body.token === credential.notificationToken &&
          n.body.update.repoRev === hint.update.repoRev,
      ),
    )
    const refreshed = await credential.snapshot(f.sender.did)
    assert.equal(refreshed.commit.rev, before.commit.rev)
    assert.notEqual(refreshed.commit.rev, hint.update.repoRev)
    assert.deepEqual(
      refreshed.records.map((r) => r.cid.toString()),
      [delivery.cid],
    )
  },
)
