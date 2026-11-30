import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  AtmailError,
  recordCid,
  validateBlob,
  type Envelope,
} from '@atmail/sdk'
import {
  control,
  createActor,
  prepare,
  publish,
  retainOnce,
  rpc,
  RpcError,
  toJson,
} from '../../src/client.ts'
import { fixture, retainedRecords, type Trace } from '../support.ts'

async function refuses(
  endpoint: string,
  method: string,
  params: Record<string, unknown>,
  allowed: number[],
) {
  const url = new URL('/xrpc/' + method, endpoint)
  for (const [key, value] of Object.entries(params)) {
    url.searchParams.set(key, String(value))
  }
  const response = await fetch(url, { signal: AbortSignal.timeout(15_000) })
  assert(
    allowed.includes(response.status),
    `${method} unexpectedly returned ${response.status}`,
  )
  const error = (await response.json()) as { error: string }
  assert.equal(typeof error.error, 'string')
  assert(!JSON.stringify(error).includes('independent attachment'))
}

test(
  'isolation: mailbox blobs are private, absent from public endpoints, and scoped to their referencing space',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery, blobs } = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'private bytes',
      true,
    )
    await publish(f.sender, delivery, blobs)
    const blob = blobs[0].blob
    const params = { space: f.mailbox, repo: f.sender.did }
    await refuses(
      f.sender.endpoint,
      'com.atproto.space.getRecord',
      {
        ...params,
        collection: 'network.atmail.delivery',
        rkey: delivery.recordKey,
      },
      [401, 403],
    )
    await refuses(
      f.sender.endpoint,
      'com.atproto.space.getRepo',
      params,
      [401, 403],
    )
    await refuses(
      f.sender.endpoint,
      'com.atproto.space.getBlob',
      { ...params, cid: blob.ref.$link },
      [401, 403],
    )
    await assert.rejects(
      rpc(f.sender.endpoint, 'com.atproto.repo.getRecord', {
        repo: f.sender.did,
        collection: 'network.atmail.delivery',
        rkey: delivery.recordKey,
      }),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'RecordNotFound',
    )
    await assert.rejects(
      rpc(f.sender.endpoint, 'com.atproto.sync.getBlob', {
        did: f.sender.did,
        cid: blob.ref.$link,
      }),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'BlobNotFound',
    )

    const other = await createActor('pds-c', 'client-b')
    const otherMailbox = await other.createSpace('mailbox')
    const unrelated = await prepare(
      f.sender,
      other,
      otherMailbox,
      'no attachments',
    )
    await publish(f.sender, unrelated.delivery)
    const otherCredential = await other.authorize(otherMailbox)
    await assert.rejects(
      otherCredential.request('com.atproto.space.getBlob', f.sender.did, {
        cid: blob.ref.$link,
      }),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'BlobNotFound',
    )
    const authorized = await f.credential.request(
      'com.atproto.space.getBlob',
      f.sender.did,
      { cid: blob.ref.$link },
    )
    await validateBlob(
      blob,
      new Uint8Array(await authorized.response.arrayBuffer()),
    )
  },
)

test(
  'isolation: an authenticated transport record cannot impersonate the envelope sender',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const victim = await createActor('pds-c', 'victim')
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    const envelope = delivery.value.envelope as Envelope
    envelope.contents.sender = victim.did
    delivery.value.envelopeCid = { $link: await recordCid(envelope) }
    delivery.cid = await recordCid(delivery.value)
    await publish(f.sender, delivery)
    // MAC and repository CID verification succeeds; Atmail must still validate
    // the claimed sender against the authenticated writer in the source URI.
    const verified = await f.credential.record(f.sender.did, delivery.recordKey)
    assert.equal(verified.cid, delivery.cid)
    await assert.rejects(
      retainOnce(f.recipient, f.credential, f.sender, delivery, f.store),
      (error: unknown) =>
        error instanceof AtmailError && error.code === 'SenderMismatch',
    )
    assert.deepEqual(await retainedRecords(f), [])
    const traces = await control<Trace[]>('traces')
    assert.equal(
      traces.filter((t) => t.path === '/xrpc/com.atproto.space.applyWrites')
        .length,
      0,
    )
  },
)

test(
  'interoperability: an unfamiliar body and extension fields survive transport and retention unchanged',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    const envelope = delivery.value.envelope as Envelope
    envelope.contents.body = {
      $type: 'org.example.atmail.note',
      blocks: [{ kind: 'text', value: 'Résumé 📨' }],
      custom: { keep: true, order: [3, 1, 2] },
    }
    Object.assign(envelope, { extension: { priority: 'later' } })
    Object.assign(envelope.contents, { externalThread: 'thread-17' })
    delivery.value.envelopeCid = { $link: await recordCid(envelope) }
    delivery.cid = await recordCid(delivery.value)
    await publish(f.sender, delivery)
    const pair = await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    )
    assert.deepEqual(pair.mail.envelope, envelope)
    assert.equal(pair.mail.envelopeCid.$link, delivery.value.envelopeCid.$link)
    const records = await retainedRecords(f)
    const mail = records.find(
      (record) => record.collection === 'network.atmail.mail',
    )!
    assert.equal(mail.cid.toString(), await recordCid(pair.mail))
    assert.deepEqual(toJson(mail), pair.mail)
  },
)
