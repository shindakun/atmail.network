import assert from 'node:assert/strict'
import { test } from 'node:test'
import { AtmailClientCore as AtmailClient } from '../dist/internal/client.js'
import { recordCid, SendError } from '../dist/index.js'
import { replyAncestors } from '../dist/thread.js'
import { MemoryAdapter } from './support/memory-adapter.mjs'

const alice = 'did:example:alice'
const bob = 'did:example:bob'
const carol = 'did:example:carol'
const dave = 'did:example:dave'

function client(adapter, did) {
  return new AtmailClient({
    adapter,
    did,
    mailbox: `at:space/${did}/network.atmail.mailbox/self`,
    store: `at:space/${did}/network.atmail.store/self`,
  })
}

function delivery(adapter, recipient, key) {
  return [...adapter.deliveries.values()].find(
    (item) =>
      item.uri.startsWith(`at:space/${recipient}/`) &&
      item.value.envelope.contents.messageId === key,
  )
}

async function receive(adapter, account, did, sent, sender) {
  const original = await sender.getMail(sent.recordKey)
  const item = delivery(adapter, did, original.envelope.contents.messageId)

  return (await account.receive(item.uri)).mail
}

test('reply adds ancestry and sends recipient-specific context with one envelope identity', async () => {
  const adapter = new MemoryAdapter()
  const a = client(adapter, alice)
  const b = client(adapter, bob)
  const c = client(adapter, carol)
  const bytes = new TextEncoder().encode('ancestor attachment')
  const first = await a.send({
    to: [bob],
    bcc: [dave],
    subject: 'Hello',
    text: 'Original',
    attachments: [{ name: 'notes.txt', mimeType: 'text/plain', bytes }],
  })
  const parent = await receive(adapter, b, bob, first, a)
  const reply = await b.reply(
    parent.recordKey,
    { to: [alice], cc: [carol], text: 'Adding Carol' },
    {
      context: (recipient, envelope) =>
        recipient.did !== envelope.contents.sender,
    },
  )
  const sent = await b.getMail(reply.recordKey)
  assert.equal(sent.envelope.contents.ancestors.length, 1)
  assert.equal(
    sent.envelope.contents.ancestors[0].envelopeCid.$link,
    first.envelopeCid,
  )
  assert.equal(sent.envelope.contents.subject, 'Re: Hello')
  const toAlice = delivery(adapter, alice, sent.envelope.contents.messageId)
  const toCarol = delivery(adapter, carol, sent.envelope.contents.messageId)
  assert.deepEqual(toAlice.value.envelope, toCarol.value.envelope)
  assert.equal(toAlice.value.context, undefined)
  assert.equal(toCarol.value.context.length, 1)
  assert.notEqual(toAlice.cid, toCarol.cid)
  assert.equal(toAlice.value.envelopeCid.$link, reply.envelopeCid)
  assert.equal(await recordCid(toCarol.value.context[0]), first.envelopeCid)
  assert(
    !JSON.stringify(toCarol.value).includes(dave),
    'Never forward private Bcc metadata',
  )
  const imported = (await c.receive(toCarol.uri)).mail
  assert.deepEqual(imported.context, [parent.envelope])
  assert.equal(
    await c.getMail(first.recordKey),
    null,
    'Context is not authenticated mail from Alice',
  )
  const read = adapter.events.filter((event) => event[0] === 'readBlob').at(-1)
  assert.equal(
    read[2].writer,
    bob,
    'Read forwarded bytes through the forwarding sender',
  )
  const ctx = imported.context
  ctx[0].contents.subject = 'changed'
  assert.equal(
    imported.context[0].contents.subject,
    'Hello',
    'Snapshots are defensive copies',
  )
  assert.equal((await c.receive(toCarol.uri)).status, 'duplicate')
  assert.equal((await c.listMail()).items.length, 1)

  // Carol can carry Alice's envelope onward even without an independently
  // imported Alice message. Deleting the carrier must not resurrect it either.
  const onward = await c.reply(imported.recordKey, {
    to: [dave],
    text: 'For Dave',
  })
  const forwarded = await c.getMail(onward.recordKey)
  assert.deepEqual(
    forwarded.context.map((e) => e.contents.sender),
    [alice, bob],
  )
  await imported.delete()
  assert.equal((await c.receive(toCarol.uri)).status, 'alreadyDeleted')
  assert.equal(await c.getMail(first.recordKey), null)
})

test('missing ancestry remains a reference and explicit omission does not change ancestry', async () => {
  const adapter = new MemoryAdapter()
  const a = client(adapter, alice)
  const b = client(adapter, bob)
  const first = await a.send({ to: [bob], text: 'Parent' })
  const parent = await receive(adapter, b, bob, first, a)
  const omitted = await b.reply(
    parent.recordKey,
    { to: [alice], text: 'No context' },
    { context: 'omit' },
  )
  const item = await b.getMail(omitted.recordKey)
  assert.equal(item.context.length, 0)
  const missing = client(new MemoryAdapter(), carol)
  const sent = await missing.send({
    to: [alice],
    ancestors: item.envelope.contents.ancestors,
    text: 'References only',
  })
  assert.equal((await missing.getMail(sent.recordKey)).context.length, 0)
})

test('context limits reject before publication and retries freeze selected context and bytes', async () => {
  const adapter = new MemoryAdapter()
  const a = client(adapter, alice)
  const b = client(adapter, bob)
  const bytes = new TextEncoder().encode('parent file')
  const first = await a.send({
    to: [bob],
    text: 'Parent',
    attachments: [{ name: 'one.txt', mimeType: 'text/plain', bytes }],
  })
  const parent = await receive(adapter, b, bob, first, a)
  const count = adapter.events.filter((event) => event[0] === 'publish').length
  await assert.rejects(
    b.reply(parent.recordKey, {
      to: [carol],
      attachments: Array.from({ length: 10 }, (_, i) => ({
        name: `file-${i}`,
        mimeType: 'text/plain',
        bytes,
      })),
    }),
    { code: 'TooManyAttachments' },
  )
  assert.equal(
    adapter.events.filter((event) => event[0] === 'publish').length,
    count,
  )
  adapter.beforePublish = () => {
    throw new Error('offline')
  }

  let checkpoint
  let decisions = 0

  try {
    await b.reply(
      parent.recordKey,
      { to: [alice, carol], text: 'Retry' },
      {
        context: () => {
          decisions++

          return true
        },
      },
    )
    assert.fail('Expected interruption')
  } catch (error) {
    assert(error instanceof SendError)
    checkpoint = error.checkpoint
  }

  assert.equal(decisions, 2)
  const bad = structuredClone(checkpoint)
  bad.prepared.deliveries[0].value.context[0].contents.subject = 'Tampered'
  await assert.rejects(b.resumeSend(bad), { code: 'ContextNotAncestor' })
  const badBytes = structuredClone(checkpoint)
  badBytes.blobs[0].bytes[0] ^= 1
  await assert.rejects(b.resumeSend(badBytes), { code: 'BlobCidMismatch' })
  adapter.beforePublish = undefined
  await parent.delete()
  const sent = await client(adapter, bob).resumeSend(checkpoint)
  assert.equal(sent.status, 'sent')
  assert.equal(
    decisions,
    2,
    'Resumption does not re-run policy or fetch changed ancestors',
  )
})

test('bounded ancestry keeps the root and immediate parent', () => {
  const refs = Array.from({ length: 32 }, (_, i) => ({
    sender: alice,
    messageId: String(i),
    envelopeCid: { $link: String(i) },
  }))
  const envelope = {
    contents: { sender: bob, messageId: 'parent', ancestors: refs },
  }
  const result = replyAncestors(envelope, 'parent-cid')
  assert.equal(result.length, 32)
  assert.deepEqual(result[0], refs[0])
  assert.deepEqual(result.slice(1, -1), refs.slice(2))
  assert.equal(result.at(-1).messageId, 'parent')
})
