import type {
  BlobRef,
  Draft,
  DraftContents,
  Envelope,
  Label,
  Markdown,
  MessageRef,
  SentRecipient,
} from './types.js'
import { createBlob, envelopeCid, mailRecordKey } from './encoding.js'
import { parseAtmail, validateAtmail, ceilings } from './validation.js'
import { requireRule } from './errors.js'

export interface Keyed<T> {
  recordKey: string
  value: T
}

export interface AttachmentInput {
  name: string
  mimeType: string
  bytes: Uint8Array
}

export interface AttachmentData {
  blob: BlobRef
  bytes: Uint8Array
}

export function markdown(text: string): Markdown {
  return { $type: 'network.atmail.markdown', text }
}

export interface ComposeInput {
  to?: string[]
  cc?: string[]
  bcc?: string[]
  subject?: string
  text?: string
  attachments?: AttachmentInput[]
  ancestors?: MessageRef[]
}

export async function createDraft(
  input: ComposeInput,
  options: { recordKey?: string; now?: string } = {},
): Promise<Keyed<Draft> & { blobs: AttachmentData[] }> {
  const attachments = input.attachments ?? []
  requireRule(
    attachments.length <= ceilings.maxAttachments,
    'TooManyAttachments',
  )
  requireRule(
    attachments.every((a) => a.bytes.byteLength <= ceilings.maxAttachmentBytes),
    'AttachmentTooLarge',
  )
  requireRule(
    attachments.reduce((sum, a) => sum + a.bytes.byteLength, 0) <=
      ceilings.maxTotalAttachmentBytes,
    'AttachmentsTooLarge',
  )
  const blobs: AttachmentData[] = []

  for (const attachment of attachments) {
    const bytes = new Uint8Array(attachment.bytes)
    blobs.push({ blob: await createBlob(bytes, attachment.mimeType), bytes })
  }

  const now = options.now ?? new Date().toISOString()
  const recordKey = options.recordKey ?? crypto.randomUUID()
  const contents: DraftContents = {
    to: [...new Set(input.to ?? [])],
    cc: [...new Set(input.cc ?? [])].filter((did) => !input.to?.includes(did)),
    subject: input.subject ?? '',
    body: markdown(input.text ?? ''),
    files: attachments.map((a, attachment) => ({ attachment, name: a.name })),
    ...(input.ancestors ? { ancestors: input.ancestors } : {}),
  }
  const value = await parseAtmail(
    'network.atmail.draft',
    {
      $type: 'network.atmail.draft',
      contents,
      attachments: blobs.map((b) => b.blob),
      bcc: [...new Set(input.bcc ?? [])].filter(
        (did) => !contents.to.includes(did) && !contents.cc.includes(did),
      ),
      createdAt: now,
      updatedAt: now,
    },
    { recordKey },
  )

  return { recordKey, value, blobs }
}

export async function createLabel(
  name: string,
  color?: string,
  recordKey: string = crypto.randomUUID(),
): Promise<Keyed<Label>> {
  return {
    recordKey,
    value: await parseAtmail(
      'network.atmail.label',
      {
        $type: 'network.atmail.label',
        name,
        ...(color === undefined ? {} : { color }),
      },
      { recordKey },
    ),
  }
}

export interface FinalizedMessage {
  envelope: Envelope
  envelopeCid: string
  recordKey: string
  recipients: SentRecipient[]
}

/** This starts a NEW send. Preserve the result for retries; do not finalize again. */
export async function finalizeDraft(
  draft: Keyed<Draft>,
  sender: string,
  options: { messageId?: string; now?: string } = {},
): Promise<FinalizedMessage> {
  const value = await parseAtmail('network.atmail.draft', draft.value, {
    recordKey: draft.recordKey,
  })
  const { $type: _type, ...contents } = value.contents
  const envelope: Envelope = {
    $type: 'network.atmail.envelope',
    contents: {
      ...contents,
      messageId: options.messageId ?? crypto.randomUUID(),
      sender,
      createdAt: options.now ?? new Date().toISOString(),
    },
    attachments: value.attachments,
  }
  await validateAtmail(envelope)
  // Keep one private recipient per DID. Visible To/Cc roles take precedence
  // over Bcc without exposing the private list in the envelope.
  const recipients: SentRecipient[] = []

  for (const [role, dids] of [
    ['to', contents.to],
    ['cc', contents.cc],
    ['bcc', value.bcc],
  ] as const) {
    for (const did of dids) {
      if (!recipients.some((r) => r.did === did)) {
        recipients.push({ did, role })
      }
    }
  }

  requireRule(
    recipients.length > 0 && recipients.length <= 100,
    'InvalidRecipientCount',
  )

  return {
    envelope,
    envelopeCid: await envelopeCid(envelope),
    recordKey: await mailRecordKey(sender, envelope.contents.messageId),
    recipients,
  }
}

export async function messageReference(
  envelope: Envelope,
): Promise<MessageRef> {
  await validateAtmail(envelope)

  return {
    sender: envelope.contents.sender,
    messageId: envelope.contents.messageId,
    envelopeCid: { $link: await envelopeCid(envelope) },
  }
}
