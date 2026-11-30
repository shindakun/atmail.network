import {
  mailRecordKey,
  recordCid,
  type Envelope,
  type Mail,
  type MessageRef,
} from '@atmail/sdk'

type ResolvedAncestor =
  | { ref: MessageRef; source: 'stored'; envelope: Envelope }
  | { ref: MessageRef; source: 'context'; envelope: Envelope; sharedBy: string }
  | { ref: MessageRef; source: 'missing' }

function matches(ref: MessageRef, envelope: Envelope, cid: string) {
  return (
    ref.envelopeCid.$link === cid &&
    ref.sender === envelope.contents.sender &&
    ref.messageId === envelope.contents.messageId
  )
}

/** Resolve the bounded ancestry path using only this account's SDK reads.
 * A retained original outranks forwarded context only if its exact CID matches. */
export async function resolveHistory(
  mail: Mail,
  lookup: (key: string) => Promise<Mail | null>,
): Promise<ResolvedAncestor[]> {
  const envelope = mail.envelope as Envelope
  const refs = envelope.contents.ancestors ?? []
  const originals = await Promise.all(
    refs.map(async (ref) => {
      const original = await lookup(
        await mailRecordKey(ref.sender, ref.messageId),
      )
      return original &&
        matches(ref, original.envelope as Envelope, original.envelopeCid.$link)
        ? original
        : null
    }),
  )
  const forwarded = new Map<string, { envelope: Envelope; sharedBy: string }>()

  // A locally retained parent can carry context for an older ancestor whose
  // standalone mail record is absent. Do not recursively fetch other threads.
  for (const carrier of [
    mail,
    ...originals.filter((item): item is Mail => item !== null),
  ]) {
    for (const candidate of carrier.context ?? []) {
      const cid = await recordCid(candidate)
      if (
        refs.some((ref) => matches(ref, candidate, cid)) &&
        !forwarded.has(cid)
      ) {
        forwarded.set(cid, {
          envelope: candidate,
          sharedBy: (carrier.envelope as Envelope).contents.sender,
        })
      }
    }
  }

  return refs.map((ref, index) => {
    const original = originals[index]
    if (original) {
      return { ref, source: 'stored', envelope: original.envelope as Envelope }
    }
    const context = forwarded.get(ref.envelopeCid.$link)
    return context
      ? { ref, source: 'context', ...context }
      : { ref, source: 'missing' }
  })
}
