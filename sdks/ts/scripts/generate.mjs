import { readFile, readdir, writeFile } from 'node:fs/promises'
import { format, resolveConfig } from 'prettier'
const folder = new URL('../../../lexicons/network/atmail/', import.meta.url)
const docs = await Promise.all(
  (await readdir(folder, { recursive: true }))
    .filter((f) => f.endsWith('.json'))
    .sort()
    .map(async (f) => JSON.parse(await readFile(new URL(f, folder), 'utf8'))),
)
const names = {
  'defs#uuid': 'Uuid',
  'defs#messageRef': 'MessageRef',
  'defs#file': 'FileDescription',
  'defs#advertisedLimits': 'AdvertisedLimits',
  'defs#received': 'Received',
  'defs#sentRecipient': 'SentRecipient',
  'envelope#contents': 'EnvelopeContents',
  'draft#contents': 'DraftContents',
  'adapter.retention#main': 'RetentionMarker',
  'adapter.publicationAttempt#main': 'PublicationAttemptRecord',
  'adapter.publication#main': 'PublicationRecord',
}
const nameFor = (id, name = 'main') =>
  names[`${id.slice('network.atmail.'.length)}#${name}`] ??
  id
    .split('.')
    .at(-1)
    .replace(/^./, (c) => c.toUpperCase())
const refName = (ref, id) => {
  const [nsid, name = 'main'] = ref.startsWith('#')
    ? [id, ref.slice(1)]
    : ref.split('#')

  return nameFor(nsid, name)
}

function ts(def, id) {
  switch (def.type) {
    case 'string':
      return def.enum
        ? def.enum.map((value) => JSON.stringify(value)).join(' | ')
        : 'string'
    case 'integer':
      return 'number'
    case 'boolean':
      return 'boolean'
    case 'cid-link':
      return 'CidLink'
    case 'blob':
      return 'BlobRef'
    case 'ref':
      return refName(def.ref, id)
    case 'union':
      return [
        ...def.refs.map((r) => refName(r, id)),
        ...(def.closed ? [] : ['UnknownTyped']),
      ].join(' | ')
    case 'array':
      return `Array<${ts(def.items, id)}>`
    default:
      throw new Error(`Unsupported field type ${def.type}`)
  }
}

let source = `// Generated from lexicons/network/atmail. Run npm run generate; do not edit.\n\nexport interface CidLink { $link: string }\nexport interface BlobRef { $type: 'blob'; ref: CidLink; mimeType: string; size: number; [key: string]: unknown }\nexport interface UnknownTyped { $type: string; [key: string]: unknown }\n\n`
const records = []
const values = []

for (const doc of docs) {
  for (const [key, original] of Object.entries(doc.defs)) {
    if (original.type === 'space') {
      continue
    }

    const name = nameFor(doc.id, key)
    const def = original.type === 'record' ? original.record : original

    if (def.type !== 'object') {
      source += `export type ${name} = ${ts(def, doc.id)}\n\n`
      continue
    }

    const type = key === 'main' ? doc.id : `${doc.id}#${key}`
    const isMain = key === 'main'
    source += `export interface ${name} {\n  $type${isMain ? '' : '?'}: '${type}'\n`

    for (const [field, value] of Object.entries(def.properties)) {
      source += `  ${field}${def.required?.includes(field) ? '' : '?'}: ${ts(value, doc.id)}\n`
    }

    source += '  [key: string]: unknown\n}\n\n'
    values.push(`  '${type}': ${name}`)

    if (original.type === 'record') {
      records.push(`  '${type}': ${name}`)
    }
  }
}

source += `export interface RecordTypes {\n${records.join('\n')}\n}\nexport interface ValueTypes {\n${values.join('\n')}\n}\nexport type AtmailRecord = RecordTypes[keyof RecordTypes]\nexport type AtmailValue = ValueTypes[keyof ValueTypes]\n`

for (const [name, text] of [
  ['types.ts', source],
  [
    'lexicons.ts',
    `// Generated from the authoritative Lexicons. Do not edit.\nexport const lexicons = ${JSON.stringify(docs, null, 2)} as const\n`,
  ],
]) {
  const url = new URL(`../src/${name}`, import.meta.url)
  const formatted = await format(text, {
    ...(await resolveConfig(url)),
    parser: 'typescript',
  })

  if (process.argv.includes('--check')) {
    if ((await readFile(url, 'utf8')) !== formatted) {
      throw new Error(`${name} is stale; run npm run generate`)
    }
  } else {
    await writeFile(url, formatted)
  }
}
