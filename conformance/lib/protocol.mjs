import { createHash } from 'node:crypto'
import { encode } from '@atproto/lex-cbor'
import { cidForCbor, cidForRawBytes, enumBlobRefs, parseCid } from '@atproto/lex-data'
import { jsonToLex } from '@atproto/lex-json'
import { isValidNsid } from '@atproto/syntax'
import { loadSchemas, parseSpaceAddress } from './schemas.mjs'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const MAIL_KEY = /^[0-9a-f]{64}$/
const FIXED_LABELS = new Set(['archive', 'trash', 'screen'])
export const ceilings = Object.freeze({ maxDeliveryBytes: 524288, maxAttachments: 10, maxAttachmentBytes: 26214400, maxTotalAttachmentBytes: 26214400 })
const privateCaps = { mail: 1048576, state: 131072, draft: 1048576, label: 4096 }
const loaded = await loadSchemas()
export const schemaSet = loaded
export class ConformanceError extends Error {
  constructor(code, detail = code) { super(detail); this.code = code }
}
function requireRule(condition, code) { if (!condition) throw new ConformanceError(code) }
function uuid(value) { requireRule(typeof value === 'string' && UUID.test(value), 'InvalidUuid') }
function unique(items, code = 'DuplicateRecipient') { requireRule(new Set(items).size === items.length, code) }
function schema(ref, value) {
  const key = ref.includes('#') ? ref : `${ref}#main`
  const validator = loaded.schemas.get(key)
  requireRule(validator !== undefined, 'UnknownSchema')
  validator.validate(value)
}
export function mailRecordKey(sender, messageId) {
  return createHash('sha256').update(encode([sender, messageId])).digest('hex')
}
export async function envelopeCid(envelope) { return (await cidForCbor(encode(envelope))).toString() }
export function effectiveLimits(advertised = {}) {
  return Object.fromEntries(Object.entries(ceilings).map(([key, cap]) => [key, Math.min(advertised[key] ?? cap, cap)]))
}
export function selectVersion(advertised, supported = [1]) {
  return advertised.filter((v) => supported.includes(v)).reduce((a, b) => Math.max(a, b), 0) || undefined
}
function cborCid(value) {
  try { parseCid(value.toString(), { flavor: 'cbor' }) } catch { throw new ConformanceError('InvalidEnvelopeCid') }
}
function bodyRules(body, draft = false) {
  requireRule(body && typeof body.$type === 'string', 'MissingBodyType')
  const [nsid, fragment] = body.$type.split('#')
  requireRule(isValidNsid(nsid) && fragment !== 'main' && body.$type.split('#').length <= 2, 'InvalidBodyType')
  if (draft && body.$type !== 'network.atmail.markdown') throw new ConformanceError('UnsupportedDraftBody')
  requireRule(!('bcc' in body), 'BccLeak')
  requireRule([...enumBlobRefs(body, { strict: false })].length === 0, 'EmbeddedAttachmentBlob')
}
function contentsRules(contents, draft = false) {
  // Header types and bounds are enforced by the referenced contents Lexicon.
  if (draft) {
    for (const key of ['sender', 'messageId', 'createdAt']) requireRule(!(key in contents), 'FinalizedDraftContents')
  } else uuid(contents.messageId)
  requireRule(!('bcc' in contents), 'BccLeak')
  requireRule([...enumBlobRefs(contents, { strict: false })].length === 0, 'EmbeddedAttachmentBlob')
  unique([...contents.to, ...contents.cc])
  requireRule(contents.to.length + contents.cc.length <= 100, 'TooManyVisibleRecipients')
  const ancestors = contents.ancestors ?? []
  unique(ancestors.map((ref) => JSON.stringify([ref.sender, ref.messageId])), 'DuplicateAncestor')
  for (const ref of ancestors) {
    requireRule(draft || ref.sender !== contents.sender || ref.messageId !== contents.messageId, 'SelfAncestor')
    uuid(ref.messageId); cborCid(ref.envelopeCid)
  }
  bodyRules(contents.body, draft)
}
function attachmentRules(contents, attachments, limits = ceilings) {
  requireRule(attachments.length <= limits.maxAttachments, 'TooManyAttachments')
  requireRule(attachments.every((b) => b.size <= limits.maxAttachmentBytes), 'AttachmentTooLarge')
  requireRule(attachments.reduce((sum, b) => sum + b.size, 0) <= limits.maxTotalAttachmentBytes, 'AttachmentsTooLarge')
  requireRule(contents.files.length === attachments.length, 'AttachmentCoverage')
  const indices = contents.files.map((file) => file.attachment)
  requireRule(indices.every((i) => i >= 0 && i < attachments.length), 'AttachmentIndex')
  unique(indices, 'DuplicateAttachmentIndex')
}
function envelopeRules(envelope, limits = ceilings) {
  if (envelope.$type !== 'network.atmail.envelope') throw new ConformanceError('UnsupportedEnvelope')
  requireRule(!('bcc' in envelope), 'BccLeak')
  requireRule(!('context' in envelope) && !('context' in envelope.contents), 'NestedContext')
  contentsRules(envelope.contents)
  const { attachments, ...outside } = envelope
  requireRule([...enumBlobRefs(outside, { strict: false })].length === 0, 'EmbeddedAttachmentBlob')
  attachmentRules(envelope.contents, envelope.attachments, limits)
}
async function contextRules(envelope, context = [], limits = ceilings) {
  const ancestors = envelope.contents.ancestors ?? []
  let previous = -1
  const attachments = [...envelope.attachments]
  for (const item of context) {
    // Validate the known envelope schema without inventing an import from its claimed sender.
    schema('network.atmail.envelope', item)
    envelopeRules(item)
    const cid = await envelopeCid(item)
    const index = ancestors.findIndex((ref) => ref.envelopeCid.toString() === cid && ref.sender === item.contents.sender && ref.messageId === item.contents.messageId)
    requireRule(index >= 0, 'ContextNotAncestor')
    requireRule(index > previous, 'ContextOrder')
    previous = index
    attachments.push(...item.attachments)
  }
  requireRule(attachments.length <= limits.maxAttachments, 'TooManyAttachments')
  requireRule(attachments.every((blob) => blob.size <= limits.maxAttachmentBytes), 'AttachmentTooLarge')
  requireRule(attachments.reduce((sum, blob) => sum + blob.size, 0) <= limits.maxTotalAttachmentBytes, 'AttachmentsTooLarge')
}
function mailboxFor(value, did) {
  const ref = parseSpaceAddress(value)
  requireRule(ref?.type === 'network.atmail.mailbox', 'InvalidMailboxType')
  if (did) requireRule(ref.authority === did, 'MailboxAuthorityMismatch')
  return ref
}
async function verifyEnvelope(value) {
  requireRule(value.envelopeCid.toString() === await envelopeCid(value.envelope), 'EnvelopeCidMismatch')
}
export function validateLexicon(json, context = {}) {
  const value = jsonToLex(json)
  const [nsid, name = 'main'] = value.$type.split('#')
  const doc = loaded.byId.get(nsid)
  const definition = doc?.defs[name]
  requireRule(definition && definition.type !== 'space', 'UnknownSchema')
  schema(value.$type, value)
  loaded.checkDraftFormats(definition, value, doc.id)
  if (definition.type === 'record') {
    requireRule(context.recordKey !== undefined, 'MissingRecordKey')
    loaded.schemas.get(`${doc.id}#main`).keySchema.validate(context.recordKey)
  }
  // Validate unknown fields against the AT data model as well.
  encode(value)
  return value
}
export async function validateAtmail(json, context = {}) {
  const value = validateLexicon(json, context)
  const kind = value.$type.slice('network.atmail.'.length)
  if (privateCaps[kind]) requireRule(encode(value).length <= privateCaps[kind], 'RecordTooLarge')
  if (['draft', 'label'].includes(kind)) uuid(context.recordKey)
  if (['mail', 'state'].includes(kind)) requireRule(MAIL_KEY.test(context.recordKey), 'InvalidMailKey')
  switch (kind) {
    case 'declaration':
      unique(value.versions, 'DuplicateVersion')
      mailboxFor(value.mailbox, context.ownerDid)
      requireRule(!('store' in value), 'PrivateStoreAdvertisement')
      break
    case 'envelope': envelopeRules(value); break
    case 'markdown': bodyRules(value); break
    case 'envelope#contents': contentsRules(value); break
    case 'draft#contents': contentsRules(value, true); break
    case 'delivery': {
      requireRule(value.version === 1, 'UnsupportedVersion')
      const limits = effectiveLimits(context.limits)
      requireRule(encode(value).length <= limits.maxDeliveryBytes, 'DeliveryTooLarge')
      if (context.space) mailboxFor(context.space)
      envelopeRules(value.envelope, limits)
      await contextRules(value.envelope, value.context, limits)
      if (context.authorDid) requireRule(value.envelope.contents.sender === context.authorDid, 'SenderMismatch')
      await verifyEnvelope(value)
      break
    }
    case 'mail': {
      envelopeRules(value.envelope)
      await contextRules(value.envelope, value.context)
      await verifyEnvelope(value)
      if (value.recipients !== undefined) {
        if (context.ownerDid) requireRule(value.envelope.contents.sender === context.ownerDid, 'PrivateRecipientsOwnerMismatch')
        unique(value.recipients.map((r) => r.did))
        const { to, cc } = value.envelope.contents
        for (const did of [...to, ...cc]) requireRule(value.recipients.some((r) => r.did === did), 'MissingVisibleRecipient')
        for (const r of value.recipients) {
          const role = to.includes(r.did) ? 'to' : cc.includes(r.did) ? 'cc' : 'bcc'
          requireRule(r.role === role, 'RecipientRoleMismatch')
        }
      }
      requireRule(context.recordKey === mailRecordKey(value.envelope.contents.sender, value.envelope.contents.messageId), 'MailKeyMismatch')
      if (value.received) {
        requireRule(value.received.sender === value.envelope.contents.sender, 'SenderMismatch')
        const uri = parseSpaceAddress(value.received.deliveryUri, true)
        requireRule(uri?.writer === value.received.sender && uri.collection === 'network.atmail.delivery', 'ProvenanceMismatch')
        mailboxFor(`at:space/${uri.authority}/${uri.type}/${uri.key}`, context.ownerDid)
        cborCid(value.received.deliveryCid)
      }
      break
    }
    case 'state':
      if (value.placement === 'outbox') requireRule(value.sentAt !== undefined, 'MissingSentAt')
      value.labels.forEach((label) => requireRule(FIXED_LABELS.has(label) || UUID.test(label), 'InvalidLabel'))
      unique(value.labels, 'DuplicateLabel')
      requireRule(!value.labels.includes('screen') || value.placement === 'inbox', 'InvalidScreenPlacement')
      if (context.envelope) {
        requireRule(context.recordKey === mailRecordKey(context.envelope.contents.sender, context.envelope.contents.messageId), 'MailKeyMismatch')
      }
      break
    case 'label':
      requireRule(value.name.trim().length > 0, 'BlankLabelName')
      if (value.color !== undefined) requireRule(/^#[0-9a-f]{6}$/.test(value.color), 'InvalidLabelColor')
      break
    case 'draft':
      contentsRules(value.contents, true)
      attachmentRules(value.contents, value.attachments)
      requireRule(new Set([...value.contents.to, ...value.contents.cc, ...value.bcc]).size <= 100, 'TooManyRecipients')
      break
  }
  return value
}
export async function validateBlob(blobJson, bytes) {
  const blob = jsonToLex(blobJson)
  requireRule(bytes.byteLength === blob.size, 'BlobSizeMismatch')
  requireRule((await cidForRawBytes(bytes)).equals(blob.ref), 'BlobCidMismatch')
}
