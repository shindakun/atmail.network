import { mailAttachments } from './thread.js'
import type { BlobRef, Envelope, State } from './types.js'
import type { AttachmentData } from './compose.js'
import type { MailPair } from './send.js'
import { recordCid, mailRecordKey, validateBlob } from './encoding.js'
import { parseSpaceAddress } from './schema.js'
import {
  parseAtmail,
  validateAtmail,
  requireMailbox,
  type Limits,
} from './validation.js'
import { requireRule } from './errors.js'

/** The caller must obtain these fields from authenticated Spaces reads, not from
 * fields claimed by the delivery. Hash checking alone does not authenticate it. */
export interface AuthenticatedDelivery {
  uri: string
  cid: string
  value: unknown
}

/** Enforce maxBytes while streaming (before allocating a full response), and use
 * authenticated Spaces blob access. The SDK additionally verifies size and CID. */
export type BlobReader = (
  blob: BlobRef,
  options: { maxBytes: number },
) => Promise<Uint8Array>

export interface ImportOptions {
  ownerDid: string
  mailbox: string
  readBlob: BlobReader
  limits?: Partial<Limits>
  receivedAt?: string
  read?: boolean
  labels?: string[]
}

export async function inspectDelivery(
  source: AuthenticatedDelivery,
  options: Omit<ImportOptions, 'readBlob'>,
): Promise<MailPair> {
  const input = structuredClone(source)
  const config = { ...options, labels: [...(options.labels ?? [])] }
  requireMailbox(config.mailbox, config.ownerDid)
  const uri = parseSpaceAddress(input.uri, true)
  requireRule(
    uri?.collection === 'network.atmail.delivery' && uri.writer && uri.rkey,
    'InvalidDeliveryUri',
  )
  requireRule(
    `at:space/${uri.authority}/${uri.type}/${uri.key}` === config.mailbox,
    'MailboxAuthorityMismatch',
  )
  const delivery = await parseAtmail('network.atmail.delivery', input.value, {
    recordKey: uri.rkey,
    authorDid: uri.writer,
    space: config.mailbox,
    limits: config.limits,
  })
  requireRule((await recordCid(delivery)) === input.cid, 'DeliveryCidMismatch')
  const envelope = delivery.envelope as Envelope
  const recordKey = await mailRecordKey(uri.writer, envelope.contents.messageId)
  const receivedAt = config.receivedAt ?? new Date().toISOString()
  const state: State = {
    $type: 'network.atmail.state',
    read: config.read ?? false,
    placement: 'inbox',
    labels: config.labels,
  }
  await validateAtmail(state, { recordKey, envelope })
  const pair: MailPair = {
    recordKey,
    mail: {
      $type: 'network.atmail.mail',
      envelope,
      envelopeCid: delivery.envelopeCid,
      storedAt: receivedAt,
      ...(delivery.context?.length ? { context: delivery.context } : {}),
      received: {
        sender: uri.writer,
        deliveryUri: input.uri,
        deliveryCid: { $link: input.cid },
        receivedAt,
      },
    },
    state,
  }
  await validateAtmail(pair.mail, { recordKey, ownerDid: config.ownerDid })

  return pair
}

export async function readAttachments(
  attachments: BlobRef[],
  readBlob: BlobReader,
): Promise<AttachmentData[]> {
  const blobs: AttachmentData[] = []

  // Callers validate metadata before fetching. Keep downloads serial so a single
  // import cannot start ten large allocations at once.
  for (const blob of attachments) {
    const bytes = new Uint8Array(
      await readBlob(structuredClone(blob), { maxBytes: blob.size }),
    )
    await validateBlob(blob, bytes)
    blobs.push({ blob: structuredClone(blob), bytes })
  }

  return blobs
}

export async function prepareImport(
  source: AuthenticatedDelivery,
  options: ImportOptions,
): Promise<MailPair & { blobs: AttachmentData[] }> {
  const pair = await inspectDelivery(source, options)
  const envelope = pair.mail.envelope as Envelope
  const blobs = await readAttachments(
    mailAttachments(envelope, pair.mail.context),
    options.readBlob,
  )

  return { ...pair, blobs }
}
