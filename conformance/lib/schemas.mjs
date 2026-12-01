import { readdir, readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import {
  LexiconIterableIndexer,
  LexiconSchemaBuilder,
  lexiconDocumentSchema,
  lexiconRecordKeySchema,
} from '@atproto/lex-document'
import { isValidAtUri, isValidDid, isValidNsid, isValidRecordKey } from '@atproto/syntax'

export const root = fileURLToPath(new URL('../../', import.meta.url))

// Published libraries predate these Spaces additions. Keep this adapter narrow:
// the emitted documents retain the real draft types and formats.
export function compatibleDocument(document) {
  const copy = structuredClone(document)
  if (copy.defs.main?.type === 'space') {
    const { key, title, collections } = copy.defs.main
    if (!lexiconRecordKeySchema.safeValidate(key).success ||
        (title !== undefined && (typeof title !== 'string' || !title.length || Buffer.byteLength(title) > 64)) ||
        !Array.isArray(collections) || collections.some((id) => !isValidNsid(id))) {
      throw new Error(`Invalid draft space definition: ${copy.id}`)
    }
    copy.defs.main = { type: 'object', properties: {} }
  }
  function walk(value) {
    if (!value || typeof value !== 'object') return
    if (value.type === 'ref' && !value.ref.includes('#')) value.ref += '#main'
    if (value.type === 'union') value.refs = value.refs.map((ref) => ref.includes('#') ? ref : `${ref}#main`)
    if (value.type === 'string' && ['space-ref', 'at-uri'].includes(value.format)) value.format = 'uri'
    for (const child of Object.values(value)) walk(child)
  }
  walk(copy)
  return copy
}

export function parseSpaceAddress(value, record = false) {
  if (typeof value !== 'string' || !value.startsWith('at:space/')) return undefined
  const parts = value.slice(9).split('/')
  if (parts.length !== (record ? 6 : 3)) return undefined
  const [authority, type, key, writer, collection, rkey] = parts
  if (!isValidDid(authority) || !isValidNsid(type) || !isValidRecordKey(key)) return undefined
  if (record && (!isValidDid(writer) || !isValidNsid(collection) || !isValidRecordKey(rkey))) return undefined
  return { authority, type, key, writer, collection, rkey }
}

export async function loadSchemas() {
  const folder = new URL('../../lexicons/network/atmail/', import.meta.url)
  const docs = await Promise.all((await readdir(folder, { recursive: true })).filter((f) => f.endsWith('.json')).sort().map(async (file) => {
    const doc = JSON.parse(await readFile(new URL(file, folder), 'utf8'))
    if (doc.id !== `network.atmail.${file.slice(0, -5).replaceAll('/', '.')}`) throw new Error(`Wrong schema path: ${file}`)
    lexiconDocumentSchema.validate(compatibleDocument(doc))
    return doc
  }))
  const byId = new Map(docs.map((doc) => [doc.id, doc]))
  const schemas = await LexiconSchemaBuilder.buildAll(new LexiconIterableIndexer(docs.map(compatibleDocument)))
  function checkDraftFormats(def, value, nsid) {
    if (value === undefined || value === null) return
    if (def.type === 'record') return checkDraftFormats(def.record, value, nsid)
    if (def.type === 'ref') {
      const [id, name = 'main'] = def.ref.startsWith('#') ? [nsid, def.ref.slice(1)] : def.ref.split('#')
      return checkDraftFormats(byId.get(id).defs[name], value, id)
    }
    if (def.type === 'union') {
      const type = value?.$type
      if (!def.refs.includes(type)) return
      return checkDraftFormats({ type: 'ref', ref: type }, value, nsid)
    }
    if (def.type === 'array' && Array.isArray(value)) {
      for (const item of value) checkDraftFormats(def.items, item, nsid)
    }
    if (def.type === 'object') {
      for (const [key, child] of Object.entries(def.properties)) checkDraftFormats(child, value[key], nsid)
    }
    if (def.type === 'string' && def.format === 'space-ref' && !parseSpaceAddress(value)) throw new Error('Invalid space-ref')
    if (def.type === 'string' && def.format === 'at-uri' && !parseSpaceAddress(value, true) && !isValidAtUri(value)) throw new Error('Invalid AT URI')
  }
  return { docs, byId, schemas, checkDraftFormats }
}
