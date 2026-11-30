import assert from 'node:assert/strict'
import { readFile, readdir } from 'node:fs/promises'
import { parseCid } from '@atproto/lex-data'
import { schemaSet, validateAtmail } from '../conformance/lib/protocol.mjs'
const fixtures = new URL('../conformance/fixtures/', import.meta.url)
const readJson = async (file) => JSON.parse(await readFile(new URL(file, fixtures), 'utf8'))
for (const doc of schemaSet.docs) {
  if (doc.defs.main?.type === 'space') {
    for (const collection of doc.defs.main.collections) assert.equal(schemaSet.byId.get(collection)?.defs.main.type, 'record')
  }
}
const ids = new Set()
for (const file of await readdir(new URL('cases/', fixtures))) {
  const fixture = await readJson(`cases/${file}`)
  assert.equal(file, `${fixture.id}.json`)
  assert(!ids.has(fixture.id)); ids.add(fixture.id)
  assert.equal(typeof fixture.expect.lexicon, 'boolean')
  assert.equal(typeof fixture.expect.atmail, 'boolean')
  if (fixture.expect.lexicon && !fixture.expect.atmail) assert.equal(typeof fixture.expect.code, 'string')
}
const transactions = await readJson('transactions.json')
for (const scenario of transactions.scenarios) {
  async function stored(record) {
    assert.equal(record.collection, record.value.$type)
    await validateAtmail(record.value, { recordKey: record.rkey, ownerDid: scenario.ownerDid })
  }
  for (const record of scenario.initial) await stored(record)
  for (const batch of [...(scenario.steps ?? []), ...(scenario.parallel ?? [])]) {
    for (const write of batch.writes) {
      assert(['create', 'update', 'delete'].includes(write.action))
      if (write.action !== 'create') parseCid(write.expectedCid, { flavor: 'cbor' })
      else assert(!('expectedCid' in write))
      if (write.value) await stored(write)
    }
  }
  for (const record of scenario.expect.final ?? []) await stored(record)
  for (const option of scenario.expect.finalAlternatives ?? []) for (const record of option) await stored(record)
}
const lifecycles = await readJson('lifecycles.json')
for (const scenario of lifecycles.scenarios) {
  for (const name of scenario.initialRecords) await readJson(`records/${name}.json`)
  assert(scenario.actions.length > 0)
  assert(Object.keys(scenario.expect).length > 0)
}
const spec = await readFile(new URL('../specs/README.md', import.meta.url), 'utf8')
for (const match of spec.matchAll(/```json\n([\s\S]*?)\n```/g)) JSON.parse(match[1])
const references = new Set([...spec.matchAll(/^\[([^\]]+)\]:/gm)].map((match) => match[1]))
for (const match of spec.matchAll(/\]\[([^\]]+)\]/g)) assert(references.has(match[1]), `Missing reference ${match[1]}`)
assert(!spec.includes('revision-token record'))
console.log(`Checked ${schemaSet.docs.length} schemas, ${ids.size} case manifests, ${transactions.scenarios.length} transaction vectors, ${lifecycles.scenarios.length} lifecycle scenario manifests, and spec references.`)
console.log('Transaction and lifecycle behavior requires a provider/client harness; these checks validate fixture integrity only.')
