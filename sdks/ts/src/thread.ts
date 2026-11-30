import type { ComposeInput } from './compose.js'
import type { Recipient } from './discovery.js'
import type { BlobRef, Envelope, MessageRef } from './types.js'

export interface SendOptions {
  /** Include locally available ancestry by default. A predicate selects context
   * per recipient before publication; false elides an envelope, never a ref. */
  context?:
    | 'include'
    | 'omit'
    | ((recipient: Recipient, envelope: Envelope) => boolean)
}

export type ReplyInput = Omit<ComposeInput, 'ancestors'>

/** Keep the root and immediate parent when bounding a reply's ancestry. */
export function replyAncestors(
  envelope: Envelope,
  envelopeCid: string,
): MessageRef[] {
  const refs = [
    ...(envelope.contents.ancestors ?? []),
    {
      sender: envelope.contents.sender,
      messageId: envelope.contents.messageId,
      envelopeCid: { $link: envelopeCid },
    },
  ]

  return structuredClone(
    refs.length <= 32 ? refs : [refs[0], ...refs.slice(-31)],
  )
}

/** Every position counts toward limits, even when two positions share bytes. */
export function mailAttachments(
  envelope: Envelope,
  context: Envelope[] = [],
): BlobRef[] {
  return [
    ...envelope.attachments,
    ...context.flatMap((item) => item.attachments),
  ]
}
