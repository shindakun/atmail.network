import { recordCid } from './encoding.js'
import { requireRule } from './errors.js'
import { validatePair } from './send.js'
import type { PairSnapshot } from './store.js'

/** Check both halves before exposing a snapshot with conditional edit actions. */
export async function validateMailSnapshot(
  pair: PairSnapshot,
  ownerDid: string,
  key: string,
): Promise<void> {
  requireRule(
    pair.mail.recordKey === key && pair.state.recordKey === key,
    'MailKeyMismatch',
  )
  await validatePair(
    { recordKey: key, mail: pair.mail.value, state: pair.state.value },
    ownerDid,
  )
  requireRule(
    pair.mail.cid === (await recordCid(pair.mail.value)) &&
      pair.state.cid === (await recordCid(pair.state.value)),
    'SnapshotCidMismatch',
  )
}
