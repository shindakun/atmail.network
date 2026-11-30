import assert from 'node:assert/strict'
import { readFile, readdir } from 'node:fs/promises'
import { test } from 'node:test'
import { encode, decode } from '@atproto/lex-cbor'
import { jsonToLex, lexToJson } from '@atproto/lex-json'
import { encode as independentEncode } from '@ipld/dag-cbor'
import { CID } from 'multiformats/cid'
import { createHash } from 'node:crypto'
import {
  validateLexicon, validateAtmail, validateBlob, mailRecordKey,
  envelopeCid, selectVersion, effectiveLimits, schemaSet,
} from '../conformance/lib/protocol.mjs'

const fixtures = new URL('../conformance/fixtures/', import.meta.url)
const readJson = async (file) => JSON.parse(await readFile(new URL(file, fixtures), 'utf8'))
const contexts = await readJson('contexts.json')
const record = (name) => readJson(`records/${name}.json`)

async function expectOutcome(value, context, expected, code) {
  const before = JSON.stringify(value)
  if (expected === 'lexicon-invalid') {
    assert.throws(() => validateLexicon(value, context))
    await assert.rejects(validateAtmail(value, context))
  } else {
    validateLexicon(value, context)
    if (expected === 'protocol-invalid') {
      await assert.rejects(validateAtmail(value, context), (error) => error.code === code, `Expected ${code}`)
    } else {
      const native = await validateAtmail(value, context)
      assert.deepEqual(lexToJson(decode(encode(native))), value)
    }
  }
  assert.equal(JSON.stringify(value), before, 'Validation must preserve the original value')
}

for (const file of (await readdir(new URL('cases/', fixtures))).sort()) {
  const fixture = await readJson(`cases/${file}`)
  test(fixture.id, () => expectOutcome(fixture.value, fixture.context,
    !fixture.expect.lexicon ? 'lexicon-invalid' : fixture.expect.atmail ? 'valid' : 'protocol-invalid', fixture.expect.code))
}

function set(value, path, data) {
  let target = value
  for (const key of path.slice(0, -1)) target = target[key] ??= {}
  target[path.at(-1)] = data
}
const encodedSize = (value) => encode(jsonToLex(value)).length
function padTo(value, size) {
  value.padding = ''
  let count = size - encodedSize(value)
  for (let i = 0; i < 10; i++) {
    assert(count >= 0)
    value.padding = 'x'.repeat(count)
    const delta = size - encodedSize(value)
    if (delta === 0) return
    count += delta
  }
  throw new Error('Unable to construct exact encoded boundary')
}
const boundaries = await readJson('boundaries.json')
for (const fixture of boundaries.cases) {
  test(fixture.id, async () => {
    const value = await record(fixture.record)
    const context = structuredClone(contexts[fixture.record] ?? {})
    if (fixture.operation === 'string') {
      set(value, fixture.path, fixture.unit.repeat(fixture.count) + fixture.suffix)
    } else if (fixture.operation === 'array') {
      const items = Array.from({ length: fixture.count }, (_, i) => {
        if (fixture.itemKind === 'sentRecipients') return i === 0 ? { did: 'did:example:bob', role: 'to' } : { did: `did:example:recipient${i}`, role: 'bcc' }
        if (fixture.itemKind === 'dids') return `did:example:recipient${i}`
        if (fixture.itemKind === 'mixedLabels' && i < 3) return ['archive', 'trash', 'screen'][i]
        if (['uuids', 'mixedLabels'].includes(fixture.itemKind)) return `00000000-0000-4000-8000-${i.toString(16).padStart(12, '0')}`
        return { ...structuredClone(boundaries.referenceItem), messageId: `00000000-0000-4000-8000-${i.toString(16).padStart(12, '0')}` }
      })
      if (fixture.record === 'draft') { value.contents.to = []; value.contents.cc = [] }
      set(value, fixture.path, items)
    } else if (fixture.operation === 'attachments') {
      const blob = value.attachments[0]
      value.attachments = Array.from({ length: fixture.count }, () => ({ ...blob, size: fixture.size }))
      value.contents.files = Array.from({ length: fixture.count }, (_, i) => ({ attachment: i, name: `file-${i}` }))
    } else if (fixture.operation === 'encoded-size') {
      padTo(value, fixture.targetBytes)
      assert.equal(encodedSize(value), fixture.targetBytes)
    } else assert.fail(`Unknown boundary operation ${fixture.operation}`)
    await expectOutcome(value, context, fixture.expected, fixture.code)
  })
}

function independentValue(value) {
  if (Array.isArray(value)) return value.map(independentValue)
  if (value && typeof value === 'object') {
    if ('$link' in value) return CID.parse(value.$link)
    if ('$bytes' in value) return Uint8Array.from(Buffer.from(value.$bytes, 'base64'))
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, independentValue(item)]))
  }
  return value
}
const canonical = await readJson('canonical.json')
for (const fixture of canonical.vectors) {
  test(`canonical ${fixture.id}`, async () => {
    const encoded = encode(jsonToLex(fixture.value))
    assert.equal(Buffer.from(encoded).toString('hex'), fixture.encodedHex)
    assert.equal(encoded.length, fixture.encodedLength)
    assert.equal(await envelopeCid(jsonToLex(fixture.value)), fixture.cid)
    const independent = independentEncode(independentValue(fixture.value))
    assert.deepEqual(Buffer.from(independent), Buffer.from(encoded))
    const parsed = CID.parse(fixture.cid)
    assert.equal(parsed.version, 1); assert.equal(parsed.code, 0x71)
    assert.equal(parsed.multihash.code, 0x12)
    assert.deepEqual(Buffer.from(parsed.multihash.digest), createHash('sha256').update(independent).digest())
  })
}
for (const fixture of canonical.mailKeys) {
  test(`mail key ${fixture.id}`, () => {
    assert.equal(mailRecordKey(fixture.sender, fixture.messageId), fixture.key)
    assert.equal(Buffer.from(independentEncode([fixture.sender, fixture.messageId])).toString('hex'), fixture.encodedHex)
  })
}
test('envelope identity preserves unknown fields and array order, ignores map insertion order', async () => {
  const value = jsonToLex(await record('envelope'))
  const reordered = Object.fromEntries(Object.entries(value).reverse())
  assert.equal(await envelopeCid(value), await envelopeCid(reordered))
  const extended = { ...value, unknown: 'committed' }
  assert.notEqual(await envelopeCid(value), await envelopeCid(extended))
  const two = structuredClone(await record('envelope'))
  two.attachments.push({ ...two.attachments[0], mimeType: 'application/octet-stream' })
  const first = await envelopeCid(jsonToLex(two))
  two.attachments.reverse()
  assert.notEqual(first, await envelopeCid(jsonToLex(two)))
})
test('message key distinguishes sender and message ID', () => {
  const f = canonical.mailKeys[0]
  assert.notEqual(mailRecordKey('did:example:other', f.messageId), f.key)
  assert.notEqual(mailRecordKey(f.sender, 'ba42e589-8e64-421d-8aca-8423c5bf141c'), f.key)
})
test('mail-key checks do not require owner context', async () => {
  const mail = await record('mail')
  const state = await record('state')
  const recordKey = mailRecordKey(mail.envelope.contents.sender, mail.envelope.contents.messageId)
  await validateAtmail(mail, { recordKey })
  await validateAtmail(state, { recordKey, envelope: mail.envelope })
  await assert.rejects(validateAtmail(mail, { recordKey: '0'.repeat(64) }), { code: 'MailKeyMismatch' })
  await assert.rejects(validateAtmail(state, { recordKey: '0'.repeat(64), envelope: mail.envelope }), { code: 'MailKeyMismatch' })
})
const blobFixture = await readJson('blobs.json')
test('blob bytes match their CID and declared size', async () => {
  const bytes = await readFile(new URL(blobFixture.file, fixtures))
  await validateBlob(blobFixture.blob, bytes)
  const cid = CID.parse(blobFixture.blob.ref.$link)
  assert.equal(cid.code, 0x55)
  assert.deepEqual(Buffer.from(cid.multihash.digest), createHash('sha256').update(bytes).digest())
  await assert.rejects(validateBlob(blobFixture.blob, Buffer.concat([bytes, Buffer.from('x')])), { code: 'BlobSizeMismatch' })
  const corrupt = Buffer.from(bytes); corrupt[0] ^= 1
  await assert.rejects(validateBlob(blobFixture.blob, corrupt), { code: 'BlobCidMismatch' })
})
const discovery = await readJson('discovery.json')
for (const [index, f] of discovery.versions.entries()) test(`version selection ${index}`, () => assert.equal(selectVersion(f.advertised, f.supported) ?? null, f.selected))
for (const [index, f] of discovery.limits.entries()) test(`effective limits ${index}`, () => assert.deepEqual(effectiveLimits(f.advertised), f.effective))
test('every schema definition is reachable from a record or space', () => {
  const definitions = new Map(schemaSet.docs.flatMap((doc) => Object.entries(doc.defs).map(([name, value]) => [`${doc.id}#${name}`, value])))
  const pending = [...definitions].filter(([key, value]) => key.endsWith('#main') && ['record', 'space'].includes(value.type)).map(([key]) => key)
  assert(pending.length > 0)
  const visited = new Set()
  function collect(value, nsid) {
    if (!value || typeof value !== 'object') return
    const refs = value.type === 'ref' ? [value.ref] : value.type === 'union' ? value.refs : value.type === 'space' ? value.collections : []
    for (const ref of refs) pending.push(ref.startsWith('#') ? nsid + ref : ref.includes('#') ? ref : `${ref}#main`)
    for (const child of Object.values(value)) collect(child, nsid)
  }
  while (pending.length) {
    const key = pending.pop()
    if (visited.has(key)) continue
    assert(definitions.has(key), `Unresolved schema reference: ${key}`)
    visited.add(key)
    collect(definitions.get(key), key.split('#')[0])
  }
  assert.deepEqual([...definitions.keys()].filter((key) => !visited.has(key)), [], 'Unused schema definitions')
  assert.equal(schemaSet.byId.get('network.atmail.envelope').defs.contents.properties.body.closed, false)
  assert.deepEqual(schemaSet.byId.get('network.atmail.envelope').defs.main.properties.contents, { type: 'ref', ref: 'network.atmail.envelope#contents' })
})
