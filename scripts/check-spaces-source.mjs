import assert from 'node:assert/strict'
import { build } from 'esbuild'
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const project = fileURLToPath(new URL('../', import.meta.url))
const upstream = process.argv[2] && path.resolve(process.argv[2])
if (!upstream) throw new Error('Usage: npm run check:spaces -- /path/to/atproto-permissioned-data')
const workspace = new Map()
for (const relative of ['packages', 'packages/lex', 'packages/internal', 'packages/oauth']) {
  for (const entry of await readdir(path.join(upstream, relative), { withFileTypes: true })) {
    if (!entry.isDirectory()) continue
    const directory = path.join(upstream, relative, entry.name)
    try {
      const pkg = JSON.parse(await readFile(path.join(directory, 'package.json'), 'utf8'))
      workspace.set(pkg.name, directory)
    } catch (error) { if (error.code !== 'ENOENT') throw error }
  }
}
const cache = path.join(project, 'node_modules', '.cache')
await mkdir(cache, { recursive: true })
const scratch = await mkdtemp(path.join(cache, 'atmail-spaces-'))
try {
  const entry = `export { lexiconDocumentSchema, LexiconSchemaBuilder, LexiconIterableIndexer } from '@atproto/lex-document'; export { jsonToLex } from '@atproto/lex-json'; export { encode } from '@atproto/lex-cbor';`
  const output = path.join(scratch, 'validator.mjs')
  await build({ stdin: { contents: entry, resolveDir: upstream, loader: 'ts' }, outfile: output,
    bundle: true, platform: 'node', format: 'esm', target: 'node22', packages: 'external', logLevel: 'error',
    plugins: [{ name: 'upstream-source', setup(builder) {
      builder.onResolve({ filter: /^@atproto(?:-labs)?\// }, ({ path: name }) => {
        const directory = workspace.get(name)
        if (directory) return { path: path.join(directory, 'src/index.ts') }
      })
    } }],
  })
  const native = await import(pathToFileURL(output))
  const directory = path.join(project, 'lexicons/network/atmail')
  const docs = await Promise.all((await readdir(directory, { recursive: true })).filter((file) => file.endsWith('.json')).sort().map(async (file) => JSON.parse(await readFile(path.join(directory, file), 'utf8'))))
  for (const doc of docs) native.lexiconDocumentSchema.validate(doc)
  // Main refs may omit #main in documents; this runtime builder expects it.
  function fullRefs(value) {
    if (!value || typeof value !== 'object') return
    if (value.type === 'ref' && !value.ref.includes('#')) value.ref += '#main'
    if (value.type === 'union') value.refs = value.refs.map((ref) => ref.includes('#') ? ref : `${ref}#main`)
    for (const child of Object.values(value)) fullRefs(child)
  }
  const compiled = structuredClone(docs); compiled.forEach(fullRefs)
  const schemas = await native.LexiconSchemaBuilder.buildAll(new native.LexiconIterableIndexer(compiled))
  const caseDirectory = path.join(project, 'conformance/fixtures/cases')
  let count = 0
  for (const file of await readdir(caseDirectory)) {
    const fixture = JSON.parse(await readFile(path.join(caseDirectory, file), 'utf8'))
    const value = native.jsonToLex(fixture.value)
    const schema = schemas.get(value.$type.includes('#') ? value.$type : `${value.$type}#main`)
    const result = schema.safeValidate(value)
    let valid = result.success && (!schema.keySchema || schema.keySchema.safeValidate(fixture.context.recordKey).success)
    try { native.encode(value) } catch { valid = false }
    assert.equal(valid, fixture.expect.lexicon, `Native Spaces schema mismatch: ${fixture.id}`)
    count++
  }
  console.log(`Raw Spaces source validation passed: ${docs.length} documents, ${schemas.size} definitions, ${count} record cases.`)
} finally { await rm(scratch, { recursive: true, force: true }) }
