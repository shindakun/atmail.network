import assert from 'node:assert/strict'
import { test } from 'node:test'
import { randomUUID } from 'node:crypto'
import {
  AtmailError,
  discoverRecipient,
  createDraft,
  finalizeDraft,
  prepareSend,
  inspectDelivery,
  type Directory,
} from '@atmail/sdk'
import {
  control,
  publish,
  rpc,
  RpcError,
  type Actor,
} from '../../src/client.ts'
import type { Fault } from '../../src/faults.ts'
import { fixture, type Trace } from '../support.ts'

const directory: Directory = {
  async resolveHandle() {
    throw new Error('These scenarios use pinned DIDs')
  },
  async getDeclaration(did) {
    const document = (await fetch(
      'https://' + did.slice('did:web:'.length) + '/.well-known/did.json',
    ).then((r) => r.json())) as {
      service: { id: string; serviceEndpoint: string }[]
    }
    const endpoint = document.service.find((s) =>
      s.id.endsWith('#atproto_pds'),
    )!.serviceEndpoint
    try {
      return (
        await rpc<{ value: unknown }>(endpoint, 'com.atproto.repo.getRecord', {
          repo: did,
          collection: 'network.atmail.declaration',
          rkey: 'self',
        })
      ).value
    } catch (error) {
      if (error instanceof RpcError && error.error === 'RecordNotFound') {
        return null
      }
      throw error
    }
  },
}

async function advertise(
  actor: Actor,
  mailbox: string,
  versions = [1],
  limits?: Record<string, number>,
) {
  await actor.call(
    'com.atproto.repo.putRecord',
    {
      repo: actor.did,
      collection: 'network.atmail.declaration',
      rkey: 'self',
      record: {
        $type: 'network.atmail.declaration',
        mailbox,
        versions,
        ...(limits ? { limits } : {}),
      },
      validate: false,
    },
    'POST',
  )
}

test(
  'discovery: missing declarations and unavailable servers stay distinct and cause no publication',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    await f.recipient.call(
      'com.atproto.repo.deleteRecord',
      {
        repo: f.recipient.did,
        collection: 'network.atmail.declaration',
        rkey: 'self',
      },
      'POST',
    )
    await assert.rejects(
      discoverRecipient(directory, f.recipient.did),
      (e: unknown) =>
        e instanceof AtmailError && e.code === 'AtmailUnavailable',
    )
    await advertise(f.recipient, f.mailbox)
    await control('faults', [
      {
        id: 'directory-offline',
        target: 'pds-b.test',
        path: '/xrpc/com.atproto.repo.getRecord',
        action: 'status',
        status: 503,
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(
      discoverRecipient(directory, f.recipient.did),
      (e: unknown) => e instanceof RpcError && e.status === 503,
    )
    assert.equal(
      (await discoverRecipient(directory, f.recipient.did)).mailbox,
      f.mailbox,
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter(
        (t) => t.path === '/xrpc/com.atproto.space.createRecord',
      ).length,
      0,
    )
  },
)

test(
  'discovery: refresh finds a replacement mailbox and unsupported versions prevent new sends',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const cached = await discoverRecipient(directory, f.recipient.did)
    const replacement = await f.recipient.createSpace('mailbox', randomUUID())
    await advertise(f.recipient, replacement, [3, 1])
    const fresh = await discoverRecipient(directory, f.recipient.did)
    assert.equal(fresh.version, 1)
    assert.notEqual(fresh.mailbox, cached.mailbox)
    const message = await finalizeDraft(
      await createDraft({ to: [f.recipient.did], text: 'refreshed' }),
      f.sender.did,
    )
    const plan = await prepareSend(message, [fresh])
    await publish(f.sender, plan.deliveries[0])
    assert.equal(
      (await (await f.recipient.authorize(replacement)).snapshot(f.sender.did))
        .records.length,
      1,
    )
    await assert.rejects(
      f.credential.snapshot(f.sender.did),
      (e: unknown) => e instanceof RpcError && e.error === 'RepoNotFound',
    )
    await advertise(f.recipient, replacement, [2])
    await assert.rejects(
      discoverRecipient(directory, f.recipient.did),
      (e: unknown) =>
        e instanceof AtmailError && e.code === 'UnsupportedVersion',
    )
  },
)

test(
  'discovery: tightened limits reject a stale sender plan at import and a refreshed plan before publication',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const cached = await discoverRecipient(directory, f.recipient.did)
    const draft = await createDraft({
      to: [f.recipient.did],
      text: 'limits',
      attachments: [
        {
          name: 'a.txt',
          mimeType: 'text/plain',
          bytes: new TextEncoder().encode('limits'),
        },
      ],
    })
    const message = await finalizeDraft(draft, f.sender.did)
    const old = await prepareSend(message, [cached])
    await advertise(f.recipient, f.mailbox, [1], { maxAttachments: 0 })
    const fresh = await discoverRecipient(directory, f.recipient.did)
    await assert.rejects(
      prepareSend(message, [fresh]),
      (e: unknown) =>
        e instanceof AtmailError && e.code === 'TooManyAttachments',
    )
    await publish(f.sender, old.deliveries[0], draft.blobs)
    const fetched = await f.credential.record(
      f.sender.did,
      old.deliveries[0].recordKey,
    )
    await assert.rejects(
      inspectDelivery(fetched, {
        ownerDid: f.recipient.did,
        mailbox: f.mailbox,
        limits: fresh.limits,
      }),
      (e: unknown) =>
        e instanceof AtmailError && e.code === 'TooManyAttachments',
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter(
        (t) => t.path === '/xrpc/com.atproto.space.applyWrites',
      ).length,
      0,
    )
  },
)

test(
  'discovery: an uncertain publication keeps its original version and mailbox after the declaration changes',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const recipient = await discoverRecipient(directory, f.recipient.did)
    const message = await finalizeDraft(
      await createDraft({ to: [f.recipient.did], text: 'pinned retry' }),
      f.sender.did,
    )
    const {
      deliveries: [delivery],
    } = await prepareSend(message, [recipient])
    await control('faults', [
      {
        id: 'ambiguous-original',
        target: 'pds-a.test',
        path: '/xrpc/com.atproto.space.createRecord',
        action: 'drop-response',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(publish(f.sender, delivery))
    const replacement = await f.recipient.createSpace('mailbox', randomUUID())
    await advertise(f.recipient, replacement, [2])
    await assert.rejects(
      discoverRecipient(directory, f.recipient.did),
      (e: unknown) =>
        e instanceof AtmailError && e.code === 'UnsupportedVersion',
    )
    const original = await f.credential.record(f.sender.did, delivery.recordKey)
    assert.equal(original.cid, delivery.cid)
    assert.equal(delivery.value.version, 1)
    await assert.rejects(
      (await f.recipient.authorize(replacement)).snapshot(f.sender.did),
      (e: unknown) => e instanceof RpcError && e.error === 'RepoNotFound',
    )
    assert.equal(
      (await control<Trace[]>('traces')).filter(
        (t) => t.path === '/xrpc/com.atproto.space.createRecord',
      ).length,
      1,
    )
  },
)
