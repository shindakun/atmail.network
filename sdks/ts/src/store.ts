import { mailAttachments } from './thread.js'
import type {
  AtmailRecord,
  BlobRef,
  Draft,
  Envelope,
  Label,
  Mail,
  State,
} from './types.js'
import type { MailPair } from './send.js'
import { validatePair } from './send.js'
import { recordCid } from './encoding.js'
import { parseSpaceAddress } from './schema.js'
import { validateAtmail } from './validation.js'
import { requireRule } from './errors.js'

export interface Store {
  ownerDid: string
  space: string
}

export interface Snapshot<T extends AtmailRecord> {
  recordKey: string
  cid: string
  value: T
}

export interface PairSnapshot {
  mail: Snapshot<Mail>
  state: Snapshot<State>
}

export interface RecordCheck {
  collection: AtmailRecord['$type']
  recordKey: string
  expected: string | null
}

export type Write =
  | { action: 'create' | 'update'; recordKey: string; value: AtmailRecord }
  | { action: 'delete'; recordKey: string; collection: AtmailRecord['$type'] }

export interface SuppressionAction {
  identity: { sender: string; messageId: string; recipient: string }
  require: 'not-deleted'
  remember: 'retained' | 'deleted'
}

/** Abstract contract, NOT a Spaces applyWrites request. An adapter must enforce
 * all checks, writes and suppression bookkeeping atomically in this store. All
 * required blob bytes must already be durably retained independently. */
export interface StorePlan {
  store: Store
  checks: RecordCheck[]
  writes: Write[]
  requiredBlobs: BlobRef[]
  suppression?: SuppressionAction
}

export type RetentionSnapshot =
  | {
      kind: 'absent'
      copySave: 'never-attempted' | 'confirmed-uncommitted' | 'uncertain'
    }
  | { kind: 'present'; pair: PairSnapshot }
  | { kind: 'deleted' }

export type RetentionResult =
  | { status: 'suppressed' }
  | { status: 'ready'; plan: StorePlan }

function checkStore(store: Store): void {
  const ref = parseSpaceAddress(store.space)
  requireRule(
    ref?.type === 'network.atmail.store' && ref.authority === store.ownerDid,
    'InvalidStore',
  )
}

async function checkSnapshot<T extends AtmailRecord>(
  snapshot: Snapshot<T>,
  ownerDid: string,
): Promise<void> {
  await validateAtmail(snapshot.value, {
    recordKey: snapshot.recordKey,
    ownerDid,
  })
  requireRule(
    (await recordCid(snapshot.value)) === snapshot.cid,
    'SnapshotCidMismatch',
  )
}

const check = (s: Snapshot<AtmailRecord>): RecordCheck => ({
  collection: s.value.$type,
  recordKey: s.recordKey,
  expected: s.cid,
})

function identity(pair: MailPair, store: Store): SuppressionAction['identity'] {
  const envelope = pair.mail.envelope as Envelope

  return {
    sender: envelope.contents.sender,
    messageId: envelope.contents.messageId,
    recipient: store.ownerDid,
  }
}

async function checkedPair(
  snapshot: PairSnapshot,
  store: Store,
): Promise<MailPair> {
  const pair = {
    recordKey: snapshot.mail.recordKey,
    mail: snapshot.mail.value,
    state: snapshot.state.value,
  }
  requireRule(
    snapshot.mail.recordKey === snapshot.state.recordKey,
    'MailKeyMismatch',
  )
  await checkSnapshot(snapshot.mail, store.ownerDid)
  await checkSnapshot(snapshot.state, store.ownerDid)
  await validatePair(pair, store.ownerDid)

  return pair
}

/** Plan first retention or a self-mail merge. A deleted identity is never
 * recreated. On CAS failure read again and explicitly reconcile; never rebase
 * old state edits. For sent copies use createSentCopy after all publications. */
export async function planRetention(
  store: Store,
  candidate: MailPair,
  snapshot: RetentionSnapshot,
): Promise<RetentionResult> {
  store = structuredClone(store)
  candidate = structuredClone(candidate)
  snapshot = structuredClone(snapshot)
  checkStore(store)
  await validatePair(candidate, store.ownerDid)
  requireRule(
    candidate.mail.received !== undefined ||
      candidate.mail.recipients !== undefined,
    'MissingRetentionProvenance',
  )

  if (candidate.mail.recipients) {
    requireRule(candidate.state.sentAt !== undefined, 'MissingSentAt')
  } else {
    requireRule(
      candidate.state.sentAt === undefined &&
        candidate.state.placement === 'inbox',
      'InvalidImportState',
    )
  }

  if (snapshot.kind === 'deleted') {
    return { status: 'suppressed' }
  }

  const plan: StorePlan = {
    store,
    checks: [],
    writes: [],
    requiredBlobs: structuredClone(
      mailAttachments(
        candidate.mail.envelope as Envelope,
        candidate.mail.context,
      ),
    ),
    suppression: {
      identity: identity(candidate, store),
      require: 'not-deleted',
      remember: 'retained',
    },
  }

  if (snapshot.kind === 'absent') {
    if (candidate.mail.recipients) {
      requireRule(
        ['never-attempted', 'confirmed-uncommitted'].includes(
          snapshot.copySave,
        ),
        'UncertainCopySave',
      )
    }

    for (const value of [candidate.mail, candidate.state]) {
      plan.checks.push({
        collection: value.$type,
        recordKey: candidate.recordKey,
        expected: null,
      })
      plan.writes.push({
        action: 'create',
        recordKey: candidate.recordKey,
        value,
      })
    }
  } else {
    const existing = await checkedPair(snapshot.pair, store)
    requireRule(existing.recordKey === candidate.recordKey, 'MailKeyMismatch')
    requireRule(
      existing.mail.envelopeCid.$link === candidate.mail.envelopeCid.$link,
      'EnvelopeConflict',
    )
    const mail = structuredClone(existing.mail)
    const state = structuredClone(existing.state)

    if (candidate.mail.received && !mail.received) {
      mail.received = candidate.mail.received
    }

    if (candidate.mail.recipients) {
      if (mail.recipients) {
        requireRule(
          (await recordCid(mail.recipients)) ===
            (await recordCid(candidate.mail.recipients)),
          'RecipientsConflict',
        )
      } else {
        mail.recipients = candidate.mail.recipients
      }

      if (state.sentAt !== undefined) {
        requireRule(state.sentAt === candidate.state.sentAt, 'SentAtConflict')
      } else {
        state.sentAt = candidate.state.sentAt
      }
    }

    await validatePair(
      { recordKey: candidate.recordKey, mail, state },
      store.ownerDid,
    )
    // Guard BOTH records even when one is unchanged; the pair may be deleted
    // concurrently, and import/save must never recreate one half.
    plan.checks.push(check(snapshot.pair.mail), check(snapshot.pair.state))

    for (const [value, observed] of [
      [mail, snapshot.pair.mail],
      [state, snapshot.pair.state],
    ] as const) {
      if ((await recordCid(value)) !== observed.cid) {
        plan.writes.push({
          action: 'update',
          recordKey: candidate.recordKey,
          value,
        })
      }
    }
  }

  return { status: 'ready', plan }
}

export async function planDeleteMail(
  store: Store,
  snapshot: PairSnapshot,
  options: { scheduled?: boolean } = {},
): Promise<StorePlan> {
  store = structuredClone(store)
  snapshot = structuredClone(snapshot)
  checkStore(store)
  const pair = await checkedPair(snapshot, store)

  if (options.scheduled) {
    requireRule(pair.state.labels.includes('trash'), 'NotTrashed')
  }

  return {
    store,
    checks: [check(snapshot.mail), check(snapshot.state)],
    writes: [pair.mail, pair.state].map((value) => ({
      action: 'delete',
      recordKey: pair.recordKey,
      collection: value.$type,
    })),
    requiredBlobs: [],
    suppression: {
      identity: identity(pair, store),
      require: 'not-deleted',
      remember: 'deleted',
    },
  }
}

export interface StateEdit {
  read?: boolean
  placement?: 'inbox' | 'outbox'
  labels?: string[]
  notes?: string | null
}

export async function planStateEdit(
  store: Store,
  observed: Snapshot<State>,
  edit: StateEdit,
): Promise<StorePlan> {
  requireRule(observed.value.$type === 'network.atmail.state', 'UnexpectedType')
  const value = structuredClone(observed.value)

  if (edit.read !== undefined) {
    value.read = edit.read
  }

  if (edit.placement !== undefined) {
    value.placement = edit.placement
  }

  if (edit.labels !== undefined) {
    value.labels = [...edit.labels]
  }

  if (edit.notes === null) {
    delete value.notes
  } else if (edit.notes !== undefined) {
    value.notes = edit.notes
  }

  return planUpdate(store, observed, value)
}

/** Whole-record CAS update. Preserve unrelated/unknown fields when preparing
 * draft or label values. No retry or automatic rebase is performed. */
export async function planUpdate<T extends Draft | Label | State>(
  store: Store,
  observed: Snapshot<T>,
  value: T,
): Promise<StorePlan> {
  store = structuredClone(store)
  observed = structuredClone(observed)
  value = structuredClone(value)
  checkStore(store)
  requireRule(
    [
      'network.atmail.draft',
      'network.atmail.label',
      'network.atmail.state',
    ].includes(observed.value.$type),
    'UnsupportedOperation',
  )
  await checkSnapshot(observed, store.ownerDid)
  requireRule(value.$type === observed.value.$type, 'UnexpectedType')

  if (value.$type === 'network.atmail.state') {
    requireRule(value.sentAt === observed.value.sentAt, 'SentAtConflict')
  }

  await validateAtmail(value, {
    recordKey: observed.recordKey,
    ownerDid: store.ownerDid,
  })

  return {
    store,
    checks: [check(observed)],
    writes:
      (await recordCid(value)) === observed.cid
        ? []
        : [{ action: 'update', recordKey: observed.recordKey, value }],
    requiredBlobs:
      value.$type === 'network.atmail.draft' ? value.attachments : [],
  }
}

export async function planCreate(
  store: Store,
  recordKey: string,
  value: Draft | Label,
): Promise<StorePlan> {
  store = structuredClone(store)
  value = structuredClone(value)
  checkStore(store)
  requireRule(
    ['network.atmail.draft', 'network.atmail.label'].includes(value.$type),
    'UnsupportedOperation',
  )
  await validateAtmail(value, { recordKey, ownerDid: store.ownerDid })

  return {
    store,
    checks: [{ collection: value.$type, recordKey, expected: null }],
    writes: [{ action: 'create', recordKey, value }],
    requiredBlobs:
      value.$type === 'network.atmail.draft' ? value.attachments : [],
  }
}

export async function planDelete(
  store: Store,
  observed: Snapshot<Draft | Label>,
): Promise<StorePlan> {
  store = structuredClone(store)
  observed = structuredClone(observed)
  checkStore(store)
  requireRule(
    ['network.atmail.draft', 'network.atmail.label'].includes(
      observed.value.$type,
    ),
    'UnsupportedOperation',
  )
  await checkSnapshot(observed, store.ownerDid)

  return {
    store,
    checks: [check(observed)],
    writes: [
      {
        action: 'delete',
        recordKey: observed.recordKey,
        collection: observed.value.$type,
      },
    ],
    requiredBlobs: [],
  }
}

export function isInDefaultView(
  state: State,
  placement: State['placement'],
): boolean {
  return (
    state.placement === placement &&
    !state.labels.some((label) =>
      ['archive', 'trash', 'screen'].includes(label),
    )
  )
}
