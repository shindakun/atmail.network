import type { ClientContext } from './internal/adapter.js'
import { abortable } from './cancellation.js'
import { compareInstants } from './datetime.js'
import { requireRule } from './errors.js'
import { MailItem } from './mail-item.js'
import { validateMailSnapshot } from './mail-snapshot.js'
import { isInDefaultView, type PairSnapshot } from './store.js'
import { FIXED_LABELS, UUID } from './validation.js'

export type MailView = 'inbox' | 'outbox' | 'all'

export interface ListMailOptions {
  /** Defaults to inbox. All includes archived, trashed, and screened mail. */
  view?: MailView
  /** Require every listed label. Use view: 'all' to include hidden mail. */
  labels?: string[]
  /** Page size, from 1 to 100. Defaults to 50. */
  limit?: number
  /** Opaque continuation for the same store, view, and label filters. */
  cursor?: string
  signal?: AbortSignal
}

export interface MailPage {
  items: MailItem[]
  cursor?: string
}

/** Normalized query passed to the adapter. Filter before applying the limit. */
export interface MailQuery {
  view: MailView
  labels: string[]
  limit: number
  cursor?: string
  signal?: AbortSignal
}

export interface MailSnapshotPage {
  items: PairSnapshot[]
  cursor?: string
}

/** Read retained mail without fetching or importing mailbox deliveries. */
export async function listStoredMail(
  context: ClientContext,
  options: ListMailOptions,
): Promise<MailPage> {
  const query = normalizeQuery(options)
  const list = context.adapter.listMail
  requireRule(
    list,
    'MailListingUnavailable',
    'The adapter must provide listMail to query retained mail.',
  )
  const page = await abortable(query.signal, () =>
    list.call(
      context.adapter,
      { ...context.store },
      {
        ...query,
        labels: [...query.labels],
      },
    ),
  )
  requireRule(
    Array.isArray(page.items) && page.items.length <= query.limit,
    'InvalidMailPage',
  )
  requireRule(
    page.cursor === undefined ||
      (typeof page.cursor === 'string' &&
        page.cursor.length > 0 &&
        page.cursor !== query.cursor &&
        page.items.length > 0),
    'InvalidMailCursor',
  )
  const items: MailItem[] = []
  const seen = new Set<string>()
  let previous: PairSnapshot | undefined

  for (const pair of page.items) {
    query.signal?.throwIfAborted()
    await validateMailSnapshot(
      pair,
      context.store.ownerDid,
      pair.mail.recordKey,
    )
    requireRule(!seen.has(pair.mail.recordKey), 'DuplicateMail')
    requireRule(matchesQuery(pair, query), 'MailQueryMismatch')
    requireRule(
      previous === undefined || compareMail(previous, pair, query.view) < 0,
      'InvalidMailOrder',
    )
    seen.add(pair.mail.recordKey)
    items.push(new MailItem(context, pair))
    previous = pair
  }

  query.signal?.throwIfAborted()

  return page.cursor === undefined ? { items } : { items, cursor: page.cursor }
}

function normalizeQuery(options: ListMailOptions): MailQuery {
  const view = options.view ?? 'inbox'
  const limit = options.limit ?? 50
  const labels = options.labels ?? []
  requireRule(['inbox', 'outbox', 'all'].includes(view), 'InvalidMailView')
  requireRule(
    Number.isSafeInteger(limit) && limit >= 1 && limit <= 100,
    'InvalidMailLimit',
  )
  requireRule(
    Array.isArray(labels) &&
      labels.length <= 100 &&
      labels.every(
        (label) =>
          typeof label === 'string' &&
          ((FIXED_LABELS as readonly string[]).includes(label) ||
            UUID.test(label)),
      ),
    'InvalidMailLabels',
  )
  requireRule(
    options.cursor === undefined ||
      (typeof options.cursor === 'string' && options.cursor.length > 0),
    'InvalidMailCursor',
  )

  return {
    view,
    labels: [...new Set(labels)].sort(),
    limit,
    cursor: options.cursor,
    signal: options.signal,
  }
}

function matchesQuery(pair: PairSnapshot, query: MailQuery): boolean {
  return (
    (query.view === 'all' || isInDefaultView(pair.state.value, query.view)) &&
    query.labels.every((label) => pair.state.value.labels.includes(label))
  )
}

function timestamp(pair: PairSnapshot, view: MailView): string {
  if (view === 'inbox') {
    return pair.mail.value.received?.receivedAt ?? pair.mail.value.storedAt
  }

  if (view === 'outbox') {
    return pair.state.value.sentAt!
  }

  return pair.mail.value.storedAt
}

function compareMail(a: PairSnapshot, b: PairSnapshot, view: MailView): number {
  const order = compareInstants(timestamp(b, view), timestamp(a, view))

  if (order) {
    return order
  }

  return a.mail.recordKey > b.mail.recordKey
    ? -1
    : a.mail.recordKey < b.mail.recordKey
      ? 1
      : 0
}
