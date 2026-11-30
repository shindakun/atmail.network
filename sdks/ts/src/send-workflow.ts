import { mailAttachments } from './thread.js'
import type { ClientContext } from './internal/adapter.js'
import { WriteConflictError } from './internal/adapter.js'
import type { Envelope } from './types.js'
import type { AttachmentData } from './compose.js'
import { recordCid, validateBlob } from './encoding.js'
import { AtmailError, requireRule } from './errors.js'
import type { MailPair, PreparedSend, Publication } from './send.js'
import {
  createSentCopy,
  sentContext,
  validatePreparedSend,
  validatePublications,
} from './send.js'
import { planRetention } from './store.js'

export interface SentMessage {
  recordKey: string
  envelopeCid: string
  /** A suppressed copy was already deleted and is deliberately not recreated. */
  status: 'sent' | 'suppressed'
}

/** SDK-local recovery data. Store with structured clone (for example IndexedDB),
 * preserving Uint8Array values. This is not an Atmail record or wire schema. */
export interface SendCheckpoint {
  version: 1
  store: string
  prepared: PreparedSend
  blobs: AttachmentData[]
  publications: Publication[]
  copy?: MailPair
  copySaveAttempted: boolean
  result?: SentMessage
}

export type SaveCheckpoint = (checkpoint: SendCheckpoint) => Promise<void>

export class SendError extends AtmailError {
  readonly checkpoint: SendCheckpoint

  constructor(cause: unknown, checkpoint: SendCheckpoint) {
    super(
      'SendInterrupted',
      'Sending stopped. Resume with client.resumeSend(error.checkpoint).',
    )
    this.name = 'SendError'
    this.cause = cause
    this.checkpoint = structuredClone(checkpoint)
  }
}

/** Validate recovery data before network side effects. A checkpoint may have
 * survived a crash or been loaded by a newer SDK, so do not trust its types. */
export async function validateCheckpoint(
  context: ClientContext,
  checkpoint: SendCheckpoint,
): Promise<void> {
  requireRule(checkpoint.version === 1, 'UnsupportedCheckpoint')
  requireRule(
    checkpoint.store === context.store.space,
    'CheckpointStoreMismatch',
  )
  requireRule(
    checkpoint.prepared.envelope.contents.sender === context.store.ownerDid,
    'SenderMismatch',
  )
  requireRule(
    typeof checkpoint.copySaveAttempted === 'boolean',
    'InvalidCheckpoint',
  )
  await validatePreparedSend(checkpoint.prepared)
  await validatePublications(checkpoint.prepared, checkpoint.publications)

  const attachments = mailAttachments(
    checkpoint.prepared.envelope,
    sentContext(checkpoint.prepared),
  )
  requireRule(
    checkpoint.blobs.length === attachments.length,
    'AttachmentCoverage',
  )

  for (const [index, blob] of attachments.entries()) {
    const supplied = checkpoint.blobs[index]
    requireRule(
      (await recordCid(blob)) === (await recordCid(supplied.blob)),
      'BlobReferenceMismatch',
    )
    await validateBlob(blob, supplied.bytes)
  }

  if (checkpoint.copy) {
    const expected = await createSentCopy(
      checkpoint.prepared,
      checkpoint.publications,
      checkpoint.copy.mail.storedAt,
    )
    requireRule(
      (await recordCid(expected)) === (await recordCid(checkpoint.copy)),
      'InvalidCheckpoint',
    )
  } else {
    requireRule(
      !checkpoint.copySaveAttempted && !checkpoint.result,
      'InvalidCheckpoint',
    )
  }

  if (checkpoint.result) {
    requireRule(
      checkpoint.result.recordKey === checkpoint.prepared.recordKey &&
        checkpoint.result.envelopeCid === checkpoint.prepared.envelopeCid &&
        ['sent', 'suppressed'].includes(checkpoint.result.status),
      'InvalidCheckpoint',
    )
  }
}

export async function runSend(
  context: ClientContext,
  input: SendCheckpoint,
  save?: SaveCheckpoint,
): Promise<SentMessage> {
  const checkpoint = structuredClone(input)
  await validateCheckpoint(context, checkpoint)

  const persist = async () => {
    await save?.(structuredClone(checkpoint))
  }

  try {
    // Persist exact identities and bytes before the first publication. Later
    // checkpoints add confirmations, allowing recovery to skip known sends.
    await persist()

    if (checkpoint.result) {
      return checkpoint.result
    }

    for (const delivery of checkpoint.prepared.deliveries) {
      if (
        checkpoint.publications.some(
          (publication) => publication.uri === delivery.uri,
        )
      ) {
        continue
      }

      const publication = await context.adapter.publishDelivery(
        structuredClone(delivery),
        structuredClone(
          checkpoint.blobs.filter((supplied) =>
            mailAttachments(
              delivery.value.envelope as Envelope,
              delivery.value.context,
            ).some((blob) => blob.ref.$link === supplied.blob.ref.$link),
          ),
        ),
      )
      requireRule(
        publication.uri === delivery.uri && publication.cid === delivery.cid,
        'PublicationMismatch',
      )
      await validatePublications(checkpoint.prepared, [publication])
      checkpoint.publications.push(structuredClone(publication))
      await persist()
    }

    checkpoint.copy ??= await createSentCopy(
      checkpoint.prepared,
      checkpoint.publications,
    )
    await persist()

    const snapshot = await context.adapter.getMail(
      context.store,
      checkpoint.prepared.recordKey,
    )
    const retention = await planRetention(
      context.store,
      checkpoint.copy,
      snapshot.kind === 'absent'
        ? {
            kind: 'absent',
            copySave: checkpoint.copySaveAttempted
              ? 'uncertain'
              : 'never-attempted',
          }
        : snapshot,
    )

    if (retention.status === 'ready' && retention.plan.writes.length > 0) {
      // Save this flag BEFORE the request. After a lost response, absence alone
      // cannot distinguish a failed save from a saved-then-deleted copy.
      const previousAttempt = checkpoint.copySaveAttempted
      checkpoint.copySaveAttempted = true

      try {
        await persist()
      } catch (error) {
        checkpoint.copySaveAttempted = previousAttempt
        throw error
      }

      try {
        await context.adapter.commit(
          retention.plan,
          structuredClone(checkpoint.blobs),
        )
      } catch (error) {
        if (error instanceof WriteConflictError) {
          checkpoint.copySaveAttempted = previousAttempt
          await persist()
        }

        throw error
      }
    }

    checkpoint.result = {
      recordKey: checkpoint.prepared.recordKey,
      envelopeCid: checkpoint.prepared.envelopeCid,
      status: retention.status === 'suppressed' ? 'suppressed' : 'sent',
    }
    await persist()

    return checkpoint.result
  } catch (error) {
    throw new SendError(error, checkpoint)
  }
}
