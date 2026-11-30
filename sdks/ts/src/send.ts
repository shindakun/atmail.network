import type { Delivery, Envelope, Mail, State } from './types.js'
import type { FinalizedMessage } from './compose.js'
import type { Recipient } from './discovery.js'
import { recordCid, mailRecordKey } from './encoding.js'
import { parseSpaceAddress } from './schema.js'
import { validateAtmail, requireMailbox } from './validation.js'
import { requireRule } from './errors.js'

export interface PreparedDelivery {
  recipient: Recipient
  recordKey: string
  uri: string
  cid: string
  value: Delivery
}

/** Client-local material, never a synchronized record. Persist before publication. */
export interface PreparedSend extends FinalizedMessage {
  deliveries: PreparedDelivery[]
}

export interface Publication {
  uri: string
  cid: string
  confirmedAt: string
}

export interface MailPair {
  recordKey: string
  mail: Mail
  state: State
}

export async function prepareSend(
  message: FinalizedMessage,
  targets: Recipient[],
  options: {
    now?: string
    recordKey?: (did: string) => string
    context?: ReadonlyMap<string, Envelope[]>
  } = {},
): Promise<PreparedSend> {
  const input = structuredClone(message)
  const recipients = structuredClone(targets)
  requireRule(
    input.envelopeCid === (await recordCid(input.envelope)),
    'EnvelopeCidMismatch',
  )
  requireRule(
    input.recordKey ===
      (await mailRecordKey(
        input.envelope.contents.sender,
        input.envelope.contents.messageId,
      )),
    'MailKeyMismatch',
  )
  const now = options.now ?? new Date().toISOString()
  // Mail validation checks all private roles, visible recipients, and owner binding.
  await validateAtmail(
    {
      $type: 'network.atmail.mail',
      envelope: input.envelope,
      envelopeCid: { $link: input.envelopeCid },
      storedAt: now,
      recipients: input.recipients,
    },
    { recordKey: input.recordKey, ownerDid: input.envelope.contents.sender },
  )
  requireRule(
    recipients.length === input.recipients.length &&
      new Set(recipients.map((r) => r.did)).size === recipients.length &&
      input.recipients.every((r) => recipients.some((t) => t.did === r.did)),
    'RecipientSetMismatch',
  )
  const deliveries: PreparedDelivery[] = []

  for (const recipient of recipients) {
    requireMailbox(recipient.mailbox, recipient.did)
    requireRule(recipient.version === 1, 'UnsupportedVersion')
    const recordKey = options.recordKey?.(recipient.did) ?? crypto.randomUUID()
    const uri = `${recipient.mailbox}/${input.envelope.contents.sender}/network.atmail.delivery/${recordKey}`
    requireRule(parseSpaceAddress(uri, true), 'InvalidDeliveryUri')
    const value: Delivery = {
      $type: 'network.atmail.delivery',
      version: 1,
      envelope: structuredClone(input.envelope),
      envelopeCid: { $link: input.envelopeCid },
      createdAt: now,
      ...(options.context?.get(recipient.did)?.length
        ? { context: structuredClone(options.context.get(recipient.did)!) }
        : {}),
    }
    await validateAtmail(value, {
      recordKey,
      authorDid: input.envelope.contents.sender,
      space: recipient.mailbox,
      limits: recipient.limits,
    })
    deliveries.push({
      recipient,
      recordKey,
      uri,
      cid: await recordCid(value),
      value,
    })
  }

  const prepared = { ...input, deliveries }
  // Validate the retained union before any recipient sees a publication.
  await validateAtmail(
    {
      $type: 'network.atmail.mail',
      envelope: input.envelope,
      envelopeCid: { $link: input.envelopeCid },
      storedAt: now,
      recipients: input.recipients,
      context: sentContext(prepared),
    },
    { recordKey: input.recordKey, ownerDid: input.envelope.contents.sender },
  )

  return prepared
}

/** Build the outgoing copy after every publication is confirmed by the sender's
 * host. Confirmations are trusted client observations, not recipient receipts. */
export async function createSentCopy(
  prepared: PreparedSend,
  publications: Publication[],
  storedAt = new Date().toISOString(),
): Promise<MailPair> {
  const send = structuredClone(prepared)
  const confirmed = structuredClone(publications)
  await validatePreparedSend(send)
  requireRule(
    confirmed.length === send.deliveries.length,
    'IncompletePublication',
  )
  await validatePublications(send, confirmed)
  const sentAt = confirmed.map((p) => p.confirmedAt).sort(compareTimestamps)[0]
  const pair: MailPair = {
    recordKey: send.recordKey,
    mail: {
      $type: 'network.atmail.mail',
      envelope: send.envelope,
      envelopeCid: { $link: send.envelopeCid },
      recipients: send.recipients,
      storedAt,
      ...(sentContext(send).length ? { context: sentContext(send) } : {}),
    },
    state: {
      $type: 'network.atmail.state',
      read: true,
      placement: 'outbox',
      labels: [],
      sentAt,
    },
  }
  await validatePair(pair, send.envelope.contents.sender)

  return pair
}

export async function validatePair(
  pair: MailPair,
  ownerDid: string,
): Promise<void> {
  requireRule(
    pair.mail.$type === 'network.atmail.mail' &&
      pair.state.$type === 'network.atmail.state',
    'UnexpectedType',
  )
  await validateAtmail(pair.mail, { recordKey: pair.recordKey, ownerDid })
  await validateAtmail(pair.state, {
    recordKey: pair.recordKey,
    ownerDid,
    envelope: pair.mail.envelope as Envelope,
  })
}

// Datetime allows fractional precision beyond Date's milliseconds. Compare the
// whole second and the full fraction, with a stable tie-break for equal instants.
function compareTimestamps(a: string, b: string): number {
  const seconds =
    Math.floor(Date.parse(a) / 1000) - Math.floor(Date.parse(b) / 1000)

  if (seconds) {
    return seconds
  }

  const af = a.match(/\.(\d+)/)?.[1] ?? ''
  const bf = b.match(/\.(\d+)/)?.[1] ?? ''
  const width = Math.max(af.length, bf.length)
  const x = af.padEnd(width, '0')
  const y = bf.padEnd(width, '0')

  return x < y ? -1 : x > y ? 1 : a < b ? -1 : a > b ? 1 : 0
}

/** Validate persisted send material before allowing any publication. */
export async function validatePreparedSend(send: PreparedSend): Promise<void> {
  const sender = send.envelope.contents.sender
  await validateAtmail(
    {
      $type: 'network.atmail.mail',
      envelope: send.envelope,
      envelopeCid: { $link: send.envelopeCid },
      storedAt: send.envelope.contents.createdAt,
      recipients: send.recipients,
      context: sentContext(send),
    },
    { recordKey: send.recordKey, ownerDid: sender },
  )

  requireRule(
    send.deliveries.length === send.recipients.length &&
      send.deliveries.length > 0,
    'IncompletePublication',
  )
  const deliveryRecipients = new Set(
    send.deliveries.map((delivery) => delivery.recipient.did),
  )
  requireRule(
    deliveryRecipients.size === send.deliveries.length &&
      send.recipients.every((recipient) =>
        deliveryRecipients.has(recipient.did),
      ),
    'RecipientSetMismatch',
  )

  for (const delivery of send.deliveries) {
    requireMailbox(delivery.recipient.mailbox, delivery.recipient.did)
    requireRule(delivery.recipient.version === 1, 'UnsupportedVersion')
    requireRule(
      delivery.uri ===
        `${delivery.recipient.mailbox}/${sender}/network.atmail.delivery/${delivery.recordKey}`,
      'InvalidDeliveryUri',
    )
    await validateAtmail(delivery.value, {
      recordKey: delivery.recordKey,
      authorDid: sender,
      space: delivery.recipient.mailbox,
      limits: delivery.recipient.limits,
    })
    requireRule(
      (await recordCid(delivery.value)) === delivery.cid &&
        delivery.value.envelopeCid.$link === send.envelopeCid,
      'DeliveryCidMismatch',
    )
  }
}

export async function validatePublications(
  send: PreparedSend,
  publications: Publication[],
): Promise<void> {
  requireRule(
    new Set(publications.map((publication) => publication.uri)).size ===
      publications.length,
    'IncompletePublication',
  )

  for (const publication of publications) {
    const delivery = send.deliveries.find(
      (candidate) => candidate.uri === publication.uri,
    )
    requireRule(delivery?.cid === publication.cid, 'IncompletePublication')
    await validateAtmail(
      {
        $type: 'network.atmail.state',
        read: true,
        placement: 'outbox',
        labels: [],
        sentAt: publication.confirmedAt,
      },
      { recordKey: send.recordKey },
    )
  }
}

/** Union of delivered context in ancestry order, for the sender's retained copy. */
export function sentContext(send: PreparedSend): Envelope[] {
  const supplied = send.deliveries.flatMap(
    (delivery) => delivery.value.context ?? [],
  )

  return (send.envelope.contents.ancestors ?? []).flatMap((ref) => {
    const item = supplied.find(
      (item) =>
        item.contents.sender === ref.sender &&
        item.contents.messageId === ref.messageId,
    )

    return item ? [structuredClone(item)] : []
  })
}
