import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { test } from 'node:test'
import {
  mailRecordKey,
  recordCid,
  type Envelope,
  type Mail,
  type MessageRef,
} from '@atmail/sdk'
import { resolveHistory } from './history.ts'

function envelope(
  sender: string,
  text: string,
  ancestors: MessageRef[] = [],
): Envelope {
  return {
    $type: 'network.atmail.envelope',
    contents: {
      sender,
      messageId: randomUUID(),
      to: ['did:example:reader'],
      cc: [],
      subject: text,
      body: { $type: 'network.atmail.markdown', text },
      files: [],
      createdAt: '2026-11-30T00:00:00Z',
      ancestors,
    },
    attachments: [],
  }
}
async function ref(value: Envelope): Promise<MessageRef> {
  return {
    sender: value.contents.sender,
    messageId: value.contents.messageId,
    envelopeCid: { $link: await recordCid(value) },
  }
}
async function retained(
  value: Envelope,
  context: Envelope[] = [],
): Promise<Mail> {
  return {
    $type: 'network.atmail.mail',
    envelope: value,
    envelopeCid: { $link: await recordCid(value) },
    context,
    storedAt: '2026-11-30T00:00:00Z',
  }
}
async function store(...envelopes: Envelope[]) {
  const records = new Map<string, Mail>()
  for (const value of envelopes) {
    records.set(
      await mailRecordKey(value.contents.sender, value.contents.messageId),
      await retained(value),
    )
  }
  return records
}

test('a root message has no history or ancestor lookups', async () => {
  const result = await resolveHistory(
    await retained(envelope('did:example:alice', 'Root')),
    async () => assert.fail('Unexpected lookup'),
  )
  assert.deepEqual(result, [])
})

test('resolves ancestry from retained mail with no delivered context', async () => {
  const first = envelope('did:example:alice', 'Original')
  const second = envelope('did:example:bob', 'Reply', [await ref(first)])
  const current = envelope('did:example:alice', 'Next reply', [
    await ref(first),
    await ref(second),
  ])
  const records = await store(first, second)
  const lookedUp: string[] = []
  const result = await resolveHistory(await retained(current), async (key) => {
    lookedUp.push(key)
    return records.get(key) ?? null
  })
  assert.deepEqual(new Set(lookedUp), new Set(records.keys()))
  assert.deepEqual(
    result.map((item) => item.source),
    ['stored', 'stored'],
  )
  assert.deepEqual(
    result.map(
      (item) => item.source === 'stored' && item.envelope.contents.subject,
    ),
    ['Original', 'Reply'],
  )
})

test('prefers an exact stored original to forwarded context', async () => {
  const original = envelope('did:example:alice', 'Original')
  const current = envelope('did:example:bob', 'Forward', [await ref(original)])
  const result = await resolveHistory(
    await retained(current, [original]),
    async () => retained(original),
  )
  assert.equal(result[0].source, 'stored')
})

test('keeps mixed stored, forwarded, and unavailable ancestors in path order', async () => {
  const a = envelope('did:example:alice', 'Stored')
  const b = envelope('did:example:bob', 'Forwarded', [await ref(a)])
  const c = envelope('did:example:carol', 'Missing', [
    await ref(a),
    await ref(b),
  ])
  const current = envelope('did:example:reader', 'Current', [
    await ref(a),
    await ref(b),
    await ref(c),
  ])
  const records = await store(a)
  const result = await resolveHistory(
    await retained(current, [b]),
    async (key) => records.get(key) ?? null,
  )
  assert.deepEqual(
    result.map((item) => item.source),
    ['stored', 'context', 'missing'],
  )
  assert.equal(
    result[1].source === 'context' && result[1].sharedBy,
    'did:example:reader',
  )
  assert.deepEqual(result[2].ref, await ref(c))
})

test('does not substitute a different envelope with the same sender and message ID', async () => {
  const original = envelope('did:example:alice', 'Referenced version')
  const changed = structuredClone(original)
  changed.contents.subject = 'Different version'
  const current = envelope('did:example:bob', 'Current', [await ref(original)])
  const lookup = async () => retained(changed)
  const fallback = await resolveHistory(
    await retained(current, [original]),
    lookup,
  )
  assert.equal(fallback[0].source, 'context')
  const missing = await resolveHistory(
    await retained(current, [changed]),
    lookup,
  )
  assert.equal(missing[0].source, 'missing')
})

test('an exact retained parent can supply older context with its own attribution', async () => {
  const old = envelope('did:example:alice', 'Earlier forwarded message')
  const parent = envelope('did:example:bob', 'Parent', [await ref(old)])
  const current = envelope('did:example:carol', 'Current', [
    await ref(old),
    await ref(parent),
  ])
  const parentKey = await mailRecordKey(
    parent.contents.sender,
    parent.contents.messageId,
  )
  const lookedUp: string[] = []
  const result = await resolveHistory(await retained(current), async (key) => {
    lookedUp.push(key)
    return key === parentKey ? retained(parent, [old]) : null
  })
  assert.deepEqual(
    result.map((item) => item.source),
    ['context', 'stored'],
  )
  assert.equal(
    result[0].source === 'context' && result[0].sharedBy,
    parent.contents.sender,
  )
  assert.equal(lookedUp.length, 2, 'Only explicit ancestor refs are fetched')
})

test('lookup failures remain errors rather than being presented as missing history', async () => {
  const parent = envelope('did:example:alice', 'Parent')
  const current = envelope('did:example:bob', 'Reply', [await ref(parent)])
  const failure = new Error('Store unavailable')
  await assert.rejects(
    resolveHistory(await retained(current), async () => {
      throw failure
    }),
    (error) => error === failure,
  )
})
