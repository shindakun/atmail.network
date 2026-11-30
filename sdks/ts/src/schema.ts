import {
  LexiconIterableIndexer,
  LexiconSchemaBuilder,
  lexiconDocumentSchema,
  lexiconRecordKeySchema,
} from '@atproto/lex-document'
import { jsonToLex, type JsonValue } from '@atproto/lex-json'
import { encode } from '@atproto/lex-cbor'
import {
  isValidAtUri,
  isValidDid,
  isValidNsid,
  isValidRecordKey,
} from '@atproto/syntax'
import { lexicons } from './lexicons.js'
import { requireRule } from './errors.js'

export interface SpaceAddress {
  authority: string
  type: string
  key: string
  writer?: string
  collection?: string
  rkey?: string
}

export function parseSpaceAddress(
  value: unknown,
  record = false,
): SpaceAddress | undefined {
  if (typeof value !== 'string' || !value.startsWith('at:space/')) {
    return undefined
  }

  const parts = value.slice(9).split('/')

  if (parts.length !== (record ? 6 : 3)) {
    return undefined
  }

  const [authority, type, key, writer, collection, rkey] = parts

  if (!isValidDid(authority) || !isValidNsid(type) || !isValidRecordKey(key)) {
    return undefined
  }

  if (
    record &&
    (!isValidDid(writer) || !isValidNsid(collection) || !isValidRecordKey(rkey))
  ) {
    return undefined
  }

  return { authority, type, key, writer, collection, rkey }
}

// This boundary handles draft Spaces Lexicon syntax absent from the published
// builder. Raw bundled documents remain unchanged. All records still pass the
// official builder; the recursive pass enforces the draft URI formats.
interface Definition {
  type: string
  ref?: string
  refs?: string[]
  format?: string
  record?: Definition
  items?: Definition
  properties?: Record<string, Definition>
  key?: string
  title?: string
  collections?: string[]
}
interface Document {
  id: string
  defs: Record<string, Definition>
}
const docs = lexicons as unknown as Document[]
const byId = new Map(docs.map((doc) => [doc.id, doc]))

function compatibleDocument(document: Document) {
  const copy = structuredClone(document)

  if (copy.defs.main?.type === 'space') {
    const { key, title, collections } = copy.defs.main
    requireRule(
      lexiconRecordKeySchema.safeValidate(key).success &&
        (title === undefined ||
          (title.length > 0 && new TextEncoder().encode(title).length <= 64)) &&
        Array.isArray(collections) &&
        collections.every(isValidNsid),
      'InvalidSpaceDefinition',
    )
    copy.defs.main = { type: 'object', properties: {} }
  }

  function walk(value: unknown): void {
    if (!value || typeof value !== 'object') {
      return
    }

    const def = value as Definition

    if (def.type === 'ref' && !def.ref!.includes('#')) {
      def.ref += '#main'
    }

    if (def.type === 'union') {
      def.refs = def.refs!.map((ref) =>
        ref.includes('#') ? ref : `${ref}#main`,
      )
    }

    if (
      def.type === 'string' &&
      ['space-ref', 'at-uri'].includes(def.format!)
    ) {
      def.format = 'uri'
    }

    for (const child of Object.values(value)) {
      walk(child)
    }
  }

  walk(copy)

  return lexiconDocumentSchema.validate(copy)
}

const schemas = await LexiconSchemaBuilder.buildAll(
  new LexiconIterableIndexer(docs.map(compatibleDocument)),
)

function checkFormats(def: Definition, value: unknown, nsid: string): void {
  if (value === undefined || value === null) {
    return
  }

  if (def.type === 'record') {
    return checkFormats(def.record!, value, nsid)
  }

  if (def.type === 'ref') {
    const [id, name = 'main'] = def.ref!.startsWith('#')
      ? [nsid, def.ref!.slice(1)]
      : def.ref!.split('#')

    return checkFormats(byId.get(id)!.defs[name], value, id)
  }

  if (def.type === 'union') {
    const type = (value as { $type: string }).$type

    if (def.refs!.includes(type)) {
      checkFormats({ type: 'ref', ref: type }, value, nsid)
    }
  }

  if (def.type === 'array' && Array.isArray(value)) {
    for (const item of value) {
      checkFormats(def.items!, item, nsid)
    }
  }

  if (def.type === 'object') {
    for (const [key, child] of Object.entries(def.properties!)) {
      checkFormats(child, (value as Record<string, unknown>)[key], nsid)
    }
  }

  if (def.type === 'string' && def.format === 'space-ref') {
    requireRule(parseSpaceAddress(value), 'InvalidSpaceRef')
  }

  if (def.type === 'string' && def.format === 'at-uri') {
    requireRule(
      parseSpaceAddress(value, true) ||
        (typeof value === 'string' && isValidAtUri(value)),
      'InvalidAtUri',
    )
  }
}

/** Lexicon validation only; use validateAtmail for protocol rules and context. */
export function validateLexicon(
  json: unknown,
  context: { recordKey?: string } = {},
): void {
  requireRule(
    json &&
      typeof json === 'object' &&
      '$type' in json &&
      typeof json.$type === 'string',
    'MissingType',
  )
  const value = jsonToLex(json as JsonValue)
  const [nsid, name = 'main'] = json.$type.split('#')
  const doc = byId.get(nsid)
  const definition = doc?.defs[name]
  requireRule(definition && definition.type !== 'space', 'UnknownSchema')
  const validator = schemas.get(`${nsid}#${name}`)
  requireRule(validator && 'validate' in validator, 'UnknownSchema')
  validator.validate(value)
  checkFormats(definition, value, nsid)

  if (definition.type === 'record') {
    requireRule(context.recordKey !== undefined, 'MissingRecordKey')
    // buildAll's union omits RecordSchema's additional keySchema member.
    const record = validator as unknown as {
      keySchema: { validate(key: string): unknown }
    }
    record.keySchema.validate(context.recordKey)
  }

  encode(value)
}
