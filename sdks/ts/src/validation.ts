import { enumBlobRefs, parseCid } from '@atproto/lex-data'
import { jsonToLex, type JsonValue } from '@atproto/lex-json'
import { isValidNsid } from '@atproto/syntax'
import type {
  AdvertisedLimits,
  AtmailValue,
  BlobRef,
  DraftContents,
  Envelope,
  EnvelopeContents,
  UnknownTyped,
  ValueTypes,
} from './types.js'
import { encodeValue, envelopeCid, mailRecordKey } from './encoding.js'
import { parseSpaceAddress, validateLexicon } from './schema.js'
import { requireRule } from './errors.js'

export const UUID =
  /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

export const FIXED_LABELS = Object.freeze([
  'archive',
  'trash',
  'screen',
] as const)

export const ceilings = Object.freeze({
  maxDeliveryBytes: 524288,
  maxAttachments: 10,
  maxAttachmentBytes: 26214400,
  maxTotalAttachmentBytes: 26214400,
})

export type Limits = { -readonly [K in keyof typeof ceilings]: number }

const privateCaps: Record<string, number> = {
  mail: 1048576,
  state: 131072,
  draft: 1048576,
  label: 4096,
}

export interface ValidationContext {
  recordKey?: string
  ownerDid?: string
  authorDid?: string
  space?: string
  limits?: AdvertisedLimits
  envelope?: Envelope
}

function uuid(value: unknown): void {
  requireRule(typeof value === 'string' && UUID.test(value), 'InvalidUuid')
}

function unique(items: unknown[], code = 'DuplicateRecipient'): void {
  requireRule(new Set(items).size === items.length, code)
}

export function effectiveLimits(advertised: AdvertisedLimits = {}): Limits {
  const result: Limits = { ...ceilings }

  for (const key of Object.keys(ceilings) as Array<keyof Limits>) {
    const n = advertised[key] ?? ceilings[key]
    requireRule(
      Number.isSafeInteger(n) && n >= (key === 'maxAttachments' ? 0 : 1),
      'InvalidLimit',
    )
    result[key] = Math.min(n, ceilings[key])
  }

  return result
}

export function selectVersion(
  advertised: readonly number[],
  supported: readonly number[] = [1],
): number | undefined {
  return (
    advertised
      .filter((v) => supported.includes(v))
      .reduce((a, b) => Math.max(a, b), 0) || undefined
  )
}

function cborCid(value: string): void {
  try {
    parseCid(value, { flavor: 'cbor' })
  } catch {
    requireRule(false, 'InvalidEnvelopeCid')
  }
}

function noBlobs(value: unknown): void {
  requireRule(
    [...enumBlobRefs(jsonToLex(value as JsonValue), { strict: false })]
      .length === 0,
    'EmbeddedAttachmentBlob',
  )
}

function bodyRules(body: UnknownTyped, draft = false): void {
  requireRule(body && typeof body.$type === 'string', 'MissingBodyType')
  const [nsid, fragment] = body.$type.split('#')
  requireRule(
    isValidNsid(nsid) &&
      fragment !== 'main' &&
      body.$type.split('#').length <= 2,
    'InvalidBodyType',
  )
  requireRule(
    !draft || body.$type === 'network.atmail.markdown',
    'UnsupportedDraftBody',
  )
  requireRule(!('bcc' in body), 'BccLeak')
  noBlobs(body)
}

function contentsRules(
  contents: EnvelopeContents | DraftContents,
  draft = false,
): void {
  if (draft) {
    for (const key of ['sender', 'messageId', 'createdAt']) {
      requireRule(!(key in contents), 'FinalizedDraftContents')
    }
  } else {
    uuid(contents.messageId)
  }

  requireRule(!('bcc' in contents), 'BccLeak')
  noBlobs(contents)
  unique([...contents.to, ...contents.cc])
  requireRule(
    contents.to.length + contents.cc.length <= 100,
    'TooManyVisibleRecipients',
  )

  const ancestors = contents.ancestors ?? []
  unique(
    ancestors.map((ref) => JSON.stringify([ref.sender, ref.messageId])),
    'DuplicateAncestor',
  )

  for (const ref of ancestors) {
    requireRule(
      draft ||
        ref.sender !== contents.sender ||
        ref.messageId !== contents.messageId,
      'SelfAncestor',
    )
    uuid(ref.messageId)
    cborCid(ref.envelopeCid.$link)
  }

  bodyRules(contents.body, draft)
}

function attachmentRules(
  contents: EnvelopeContents | DraftContents,
  attachments: BlobRef[],
  limits: Limits = ceilings,
): void {
  requireRule(attachments.length <= limits.maxAttachments, 'TooManyAttachments')
  requireRule(
    attachments.every((b) => b.size <= limits.maxAttachmentBytes),
    'AttachmentTooLarge',
  )
  requireRule(
    attachments.reduce((sum, b) => sum + b.size, 0) <=
      limits.maxTotalAttachmentBytes,
    'AttachmentsTooLarge',
  )
  requireRule(
    contents.files.length === attachments.length,
    'AttachmentCoverage',
  )
  const indices = contents.files.map((file) => file.attachment)
  requireRule(
    indices.every((i) => i >= 0 && i < attachments.length),
    'AttachmentIndex',
  )
  unique(indices, 'DuplicateAttachmentIndex')
}

export function assertCleartextEnvelope(
  envelope: UnknownTyped,
): asserts envelope is Envelope {
  requireRule(
    envelope.$type === 'network.atmail.envelope',
    'UnsupportedEnvelope',
  )
}

function envelopeRules(
  envelope: UnknownTyped,
  limits: Limits = ceilings,
): asserts envelope is Envelope {
  assertCleartextEnvelope(envelope)
  requireRule(!('bcc' in envelope), 'BccLeak')
  requireRule(
    !('context' in envelope) && !('context' in envelope.contents),
    'NestedContext',
  )
  contentsRules(envelope.contents)
  const { attachments, ...outside } = envelope
  noBlobs(outside)
  attachmentRules(envelope.contents, attachments, limits)
}

/** Context is a flat, bounded set of exact ancestor envelopes. Its author
 * claims remain forwarded claims; only the enclosing delivery is authenticated. */
async function contextRules(
  envelope: Envelope,
  context: Envelope[] = [],
  limits: Limits = ceilings,
): Promise<void> {
  const ancestors = envelope.contents.ancestors ?? []
  let previous = -1
  const attachments = [...envelope.attachments]

  for (const item of context) {
    await validateAtmail(item)
    const cid = await envelopeCid(item)
    const index = ancestors.findIndex(
      (ref) =>
        ref.envelopeCid.$link === cid &&
        ref.sender === item.contents.sender &&
        ref.messageId === item.contents.messageId,
    )
    requireRule(index >= 0, 'ContextNotAncestor')
    requireRule(index > previous, 'ContextOrder')
    previous = index
    attachments.push(...item.attachments)
  }

  requireRule(attachments.length <= limits.maxAttachments, 'TooManyAttachments')
  requireRule(
    attachments.every((blob) => blob.size <= limits.maxAttachmentBytes),
    'AttachmentTooLarge',
  )
  requireRule(
    attachments.reduce((sum, blob) => sum + blob.size, 0) <=
      limits.maxTotalAttachmentBytes,
    'AttachmentsTooLarge',
  )
}

export function requireMailbox(value: string, did?: string): void {
  const ref = parseSpaceAddress(value)
  requireRule(ref?.type === 'network.atmail.mailbox', 'InvalidMailboxType')

  if (did !== undefined) {
    requireRule(ref.authority === did, 'MailboxAuthorityMismatch')
  }
}

/** Checks a JSON value without changing it. Context-dependent checks require the
 * corresponding context fields. High-level helpers supply these fields. */
export async function validateAtmail(
  json: unknown,
  context: ValidationContext = {},
): Promise<void> {
  validateLexicon(json, context)
  const value = json as AtmailValue
  const kind = value.$type?.slice('network.atmail.'.length) ?? ''

  if (privateCaps[kind]) {
    requireRule(
      encodeValue(value).length <= privateCaps[kind],
      'RecordTooLarge',
    )
  }

  if (['draft', 'label'].includes(kind)) {
    uuid(context.recordKey)
  }

  if (['mail', 'state'].includes(kind)) {
    requireRule(
      typeof context.recordKey === 'string' &&
        /^[0-9a-f]{64}$/.test(context.recordKey),
      'InvalidMailKey',
    )
  }

  switch (value.$type) {
    case 'network.atmail.declaration':
      unique(value.versions, 'DuplicateVersion')
      requireMailbox(value.mailbox, context.ownerDid)
      requireRule(!('store' in value), 'PrivateStoreAdvertisement')
      break
    case 'network.atmail.envelope':
      envelopeRules(value)
      break
    case 'network.atmail.markdown':
      bodyRules(value)
      break
    case 'network.atmail.envelope#contents':
      contentsRules(value)
      break
    case 'network.atmail.draft#contents':
      contentsRules(value, true)
      break
    case 'network.atmail.delivery': {
      requireRule(value.version === 1, 'UnsupportedVersion')
      const limits = effectiveLimits(context.limits)
      requireRule(
        encodeValue(value).length <= limits.maxDeliveryBytes,
        'DeliveryTooLarge',
      )

      if (context.space !== undefined) {
        requireMailbox(context.space)
      }

      envelopeRules(value.envelope, limits)
      await contextRules(value.envelope, value.context, limits)

      if (context.authorDid !== undefined) {
        requireRule(
          value.envelope.contents.sender === context.authorDid,
          'SenderMismatch',
        )
      }

      requireRule(
        value.envelopeCid.$link === (await envelopeCid(value.envelope)),
        'EnvelopeCidMismatch',
      )
      break
    }

    case 'network.atmail.mail': {
      envelopeRules(value.envelope)
      await contextRules(value.envelope, value.context)
      requireRule(
        value.envelopeCid.$link === (await envelopeCid(value.envelope)),
        'EnvelopeCidMismatch',
      )

      if (value.recipients !== undefined) {
        if (context.ownerDid !== undefined) {
          requireRule(
            value.envelope.contents.sender === context.ownerDid,
            'PrivateRecipientsOwnerMismatch',
          )
        }

        unique(value.recipients.map((r) => r.did))
        const { to, cc } = value.envelope.contents

        for (const did of [...to, ...cc]) {
          requireRule(
            value.recipients.some((r) => r.did === did),
            'MissingVisibleRecipient',
          )
        }

        for (const r of value.recipients) {
          requireRule(
            r.role ===
              (to.includes(r.did) ? 'to' : cc.includes(r.did) ? 'cc' : 'bcc'),
            'RecipientRoleMismatch',
          )
        }
      }

      requireRule(
        context.recordKey ===
          (await mailRecordKey(
            value.envelope.contents.sender,
            value.envelope.contents.messageId,
          )),
        'MailKeyMismatch',
      )

      if (value.received) {
        requireRule(
          value.received.sender === value.envelope.contents.sender,
          'SenderMismatch',
        )
        const uri = parseSpaceAddress(value.received.deliveryUri, true)
        requireRule(
          uri?.writer === value.received.sender &&
            uri.collection === 'network.atmail.delivery',
          'ProvenanceMismatch',
        )
        requireMailbox(
          `at:space/${uri.authority}/${uri.type}/${uri.key}`,
          context.ownerDid,
        )
        cborCid(value.received.deliveryCid.$link)
      }

      break
    }

    case 'network.atmail.state':
      if (value.placement === 'outbox') {
        requireRule(value.sentAt !== undefined, 'MissingSentAt')
      }

      value.labels.forEach((label) =>
        requireRule(
          (FIXED_LABELS as readonly string[]).includes(label) ||
            UUID.test(label),
          'InvalidLabel',
        ),
      )
      unique(value.labels, 'DuplicateLabel')
      requireRule(
        !value.labels.includes('screen') || value.placement === 'inbox',
        'InvalidScreenPlacement',
      )

      if (context.envelope) {
        requireRule(
          context.recordKey ===
            (await mailRecordKey(
              context.envelope.contents.sender,
              context.envelope.contents.messageId,
            )),
          'MailKeyMismatch',
        )
      }

      break
    case 'network.atmail.label':
      requireRule(value.name.trim().length > 0, 'BlankLabelName')

      if (value.color !== undefined) {
        requireRule(/^#[0-9a-f]{6}$/.test(value.color), 'InvalidLabelColor')
      }

      break
    case 'network.atmail.draft':
      contentsRules(value.contents, true)
      attachmentRules(value.contents, value.attachments)
      requireRule(
        new Set([...value.contents.to, ...value.contents.cc, ...value.bcc])
          .size <= 100,
        'TooManyRecipients',
      )
      break
  }
}

/** Validate and return an independent JSON copy with a specific TypeScript type. */
export async function parseAtmail<K extends keyof ValueTypes>(
  type: K,
  input: unknown,
  context: ValidationContext = {},
): Promise<ValueTypes[K]> {
  const value = structuredClone(input)
  requireRule(
    value &&
      typeof value === 'object' &&
      '$type' in value &&
      value.$type === type,
    'UnexpectedType',
  )
  await validateAtmail(value, context)

  return value as ValueTypes[K]
}
