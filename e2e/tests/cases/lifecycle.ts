import assert from 'node:assert/strict'
import { test } from 'node:test'
import { validateBlob, type Envelope } from '@atmail/sdk'
import {
  control,
  createActor,
  prepare,
  publish,
  retainOnce,
  RpcError,
  rpc,
} from '../../src/client.ts'
import { fixture, retainedRecords, type Trace } from '../support.ts'

async function retainedBlob(
  f: Awaited<ReturnType<typeof fixture>>,
  envelope: Envelope,
) {
  const credential = await f.recipient.authorize(f.store)
  for (const blob of envelope.attachments) {
    const { response } = await credential.request(
      'com.atproto.space.getBlob',
      f.recipient.did,
      { cid: blob.ref.$link },
    )
    await validateBlob(blob, new Uint8Array(await response.arrayBuffer()))
  }
}

test(
  'lifecycle: deleting the mailbox stops discovery and preserves independent store records and blobs',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery, blobs } = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'deleted mailbox',
      true,
    )
    await publish(f.sender, delivery, blobs)
    const pair = await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    )
    const before = (await retainedRecords(f)).map((r) => r.cid.toString())
    await f.recipient.call(
      'com.atproto.space.deleteSpace',
      { space: f.mailbox },
      'POST',
    )
    await assert.rejects(
      f.recipient.authorize(f.mailbox),
      (e: unknown) =>
        e instanceof RpcError &&
        ['SpaceDeleted', 'SpaceNotFound'].includes(e.error),
    )
    await assert.rejects(
      f.credential.writers(),
      (e: unknown) =>
        e instanceof RpcError &&
        ['SpaceNotFound', 'CredentialRevoked'].includes(e.error),
    )
    assert.deepEqual(
      (await retainedRecords(f)).map((r) => r.cid.toString()),
      before,
    )
    await retainedBlob(f, pair.mail.envelope as Envelope)
  },
)

test(
  'lifecycle: sender deactivation makes transport unavailable while retained records and blobs remain readable',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery, blobs } = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'deactivated sender',
      true,
    )
    await publish(f.sender, delivery, blobs)
    const pair = await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    )
    const before = (await retainedRecords(f)).map((r) => r.cid.toString())
    await f.sender.call('com.atproto.server.deactivateAccount', {}, 'POST')
    await assert.rejects(
      f.credential.snapshot(f.sender.did),
      (e: unknown) => e instanceof RpcError && e.error === 'RepoDeactivated',
    )
    assert.deepEqual(
      (await retainedRecords(f)).map((r) => r.cid.toString()),
      before,
    )
    await retainedBlob(f, pair.mail.envelope as Envelope)
  },
)

test(
  'credentials: member removal denies renewal and explicit revocation interrupts pagination',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const member = await createActor('pds-c', 'member')
    await f.recipient.call(
      'com.atproto.memberspace.putMembers',
      {
        space: f.mailbox,
        members: [{ did: member.did, read: true, write: false }],
      },
      'POST',
    )
    const credential = await member.authorize(f.mailbox)
    await publish(
      f.sender,
      (await prepare(f.sender, f.recipient, f.mailbox)).delivery,
    )
    const baseline = await credential.snapshot(f.sender.did)
    const before = baseline.records.map((r) => r.cid.toString())
    for (let i = 0; i < 2; i++) {
      await publish(
        f.sender,
        (await prepare(f.sender, f.recipient, f.mailbox)).delivery,
      )
    }
    await assert.rejects(
      credential.delta(f.sender.did, baseline, async (page) => {
        if (page === 1) {
          await f.recipient.call(
            'com.atproto.memberspace.removeMembers',
            { space: f.mailbox, dids: [member.did] },
            'POST',
          )
          await assert.rejects(
            member.authorize(f.mailbox),
            (error: unknown) =>
              error instanceof RpcError &&
              [
                'AccountNotAuthorized',
                'NotAuthorized',
                'SpaceNotFound',
              ].includes(error.error),
          )
          // Membership removal alone does not revoke previously issued grants.
          assert.equal(
            (await credential.snapshot(f.sender.did)).records.length,
            3,
          )
          const method = 'com.atproto.space.notifyCredentialsRevoked'
          const { token } = await f.recipient.call<{ token: string }>(
            'com.atproto.server.getServiceAuth',
            { aud: f.sender.did, lxm: method },
          )
          const { jti } = JSON.parse(
            Buffer.from(credential.token.split('.')[1], 'base64url').toString(),
          ) as { jti: string }
          await rpc(
            f.sender.endpoint,
            method,
            { space: f.mailbox, credentials: [jti] },
            { method: 'POST', headers: { authorization: 'Bearer ' + token } },
          )
          assert(
            (await control<Trace[]>('traces')).some(
              (trace) =>
                trace.path.endsWith('.notifyCredentialsRevoked') &&
                trace.status === 200,
            ),
          )
        }
      }),
      (e: unknown) => e instanceof RpcError && e.error === 'CredentialRevoked',
    )
    assert.deepEqual(
      baseline.records.map((r) => r.cid.toString()),
      before,
    )
    await assert.rejects(
      member.authorize(f.mailbox),
      (e: unknown) =>
        e instanceof RpcError &&
        ['AccountNotAuthorized', 'NotAuthorized', 'SpaceNotFound'].includes(
          e.error,
        ),
    )
    const owner = await f.recipient.authorize(f.mailbox)
    assert.equal((await owner.snapshot(f.sender.did)).records.length, 3)
  },
)
