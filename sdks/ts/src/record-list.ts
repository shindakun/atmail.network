import type { ClientContext, EditableCollection } from './internal/adapter.js'
import { abortable } from './cancellation.js'
import { compareInstants } from './datetime.js'
import { recordCid } from './encoding.js'
import { requireRule } from './errors.js'
import type { Snapshot } from './store.js'
import type { Draft, Label, RecordTypes } from './types.js'
import { parseAtmail } from './validation.js'

export interface ListRecordsOptions {
  /** Page size, from 1 to 100. Defaults to 50. */
  limit?: number
  /** Opaque continuation for this store and collection. */
  cursor?: string
  signal?: AbortSignal
}

/** Adapter query; ordering is fixed by the collection being listed. */
export interface RecordListQuery {
  limit: number
  cursor?: string
  signal?: AbortSignal
}

export interface RecordSnapshotPage<K extends EditableCollection> {
  items: Snapshot<RecordTypes[K]>[]
  cursor?: string
}

/** Read draft or label snapshots without downloading blobs or syncing mail. */
export async function listStoredRecords<K extends EditableCollection>(
  context: ClientContext,
  collection: K,
  options: ListRecordsOptions,
): Promise<RecordSnapshotPage<K>> {
  const query = normalizeQuery(options)
  const list = context.adapter.listRecords
  requireRule(
    list,
    'RecordListingUnavailable',
    'The adapter must provide listRecords to list drafts and labels.',
  )
  const page = await abortable(query.signal, () =>
    list.call(context.adapter, { ...context.store }, collection, { ...query }),
  )
  requireRule(
    Array.isArray(page.items) && page.items.length <= query.limit,
    'InvalidRecordPage',
  )
  requireRule(
    page.cursor === undefined ||
      (typeof page.cursor === 'string' &&
        page.cursor.length > 0 &&
        page.cursor !== query.cursor &&
        page.items.length > 0),
    'InvalidRecordCursor',
  )
  const items: Snapshot<RecordTypes[K]>[] = []
  const seen = new Set<string>()
  let previous: Snapshot<Draft | Label> | undefined

  for (const snapshot of page.items) {
    query.signal?.throwIfAborted()
    const checked = await validateRecordSnapshot(
      context,
      collection,
      snapshot,
      snapshot.recordKey,
    )
    requireRule(!seen.has(checked.recordKey), 'DuplicateRecord')
    requireRule(
      previous === undefined || compareRecords(previous, checked) < 0,
      'InvalidRecordOrder',
    )
    seen.add(checked.recordKey)
    items.push(checked)
    previous = checked
  }

  query.signal?.throwIfAborted()

  return page.cursor === undefined ? { items } : { items, cursor: page.cursor }
}

/** Shared by get and list so both expose the same validated, CID-bound values. */
export async function validateRecordSnapshot<K extends EditableCollection>(
  context: ClientContext,
  collection: K,
  snapshot: Snapshot<Draft | Label>,
  recordKey: string,
): Promise<Snapshot<RecordTypes[K]>> {
  requireRule(snapshot.recordKey === recordKey, 'RecordKeyMismatch')
  const value = await parseAtmail(collection, snapshot.value, {
    recordKey,
    ownerDid: context.store.ownerDid,
  })
  requireRule((await recordCid(value)) === snapshot.cid, 'SnapshotCidMismatch')

  return { recordKey, value, cid: snapshot.cid }
}

function normalizeQuery(options: ListRecordsOptions): RecordListQuery {
  const limit = options.limit ?? 50
  requireRule(
    Number.isSafeInteger(limit) && limit >= 1 && limit <= 100,
    'InvalidRecordLimit',
  )
  requireRule(
    options.cursor === undefined ||
      (typeof options.cursor === 'string' && options.cursor.length > 0),
    'InvalidRecordCursor',
  )

  return { limit, cursor: options.cursor, signal: options.signal }
}

function compareRecords(
  a: Snapshot<Draft | Label>,
  b: Snapshot<Draft | Label>,
): number {
  if (
    a.value.$type === 'network.atmail.draft' &&
    b.value.$type === 'network.atmail.draft'
  ) {
    return (
      compareInstants(b.value.updatedAt, a.value.updatedAt) ||
      compareStrings(b.recordKey, a.recordKey)
    )
  }

  requireRule(
    a.value.$type === 'network.atmail.label' &&
      b.value.$type === 'network.atmail.label',
    'UnexpectedType',
  )

  // Locale-independent ordering keeps continuation consistent across backends.
  return (
    compareStrings(a.value.name, b.value.name) ||
    compareStrings(a.recordKey, b.recordKey)
  )
}

function compareStrings(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}
