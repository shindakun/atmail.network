import type { MailboxSource, SyncRequest } from '../mailbox-source.js'
import type { MailQuery, MailSnapshotPage } from '../mail-list.js'
import type { RecordListQuery, RecordSnapshotPage } from '../record-list.js'
import type { AttachmentData } from '../compose.js'
import type { Directory } from '../discovery.js'
import type { AuthenticatedDelivery } from '../receive.js'
import type { PreparedDelivery, Publication } from '../send.js'
import type { PairSnapshot, Snapshot, Store, StorePlan } from '../store.js'
import type { BlobRef, RecordTypes } from '../types.js'
import { AtmailError } from '../errors.js'

export type MailSnapshot =
  | { kind: 'absent' }
  | { kind: 'deleted' }
  | { kind: 'present'; pair: PairSnapshot }

export type EditableCollection = 'network.atmail.draft' | 'network.atmail.label'

export interface BlobSource extends SyncRequest {
  space: string
  writer: string
  maxBytes: number
}

/** Implement once for your authenticated Spaces connection and local store.
 * Applications use AtmailClient; this boundary contains provider-specific IO. */
export interface AtmailAdapter extends Directory {
  /** Optional capability for client.syncMailbox() and client.watchMailbox(). */
  mailboxSync?: MailboxSource

  /** Reconcile uncertainty at this exact identity before trying to create it.
   * Never recreate a known publication that has since been removed. */
  publishDelivery(
    delivery: PreparedDelivery,
    blobs: AttachmentData[],
  ): Promise<Publication>

  getDelivery(
    uri: string,
    options?: SyncRequest,
  ): Promise<AuthenticatedDelivery>

  /** Enforce maxBytes while streaming, before allocating the full response. */
  readBlob(blob: BlobRef, source: BlobSource): Promise<Uint8Array>

  /** Read the pair and deletion suppression together. */
  getMail(
    store: Store,
    recordKey: string,
    options?: SyncRequest,
  ): Promise<MailSnapshot>

  /** Query complete retained pairs, excluding permanently deleted mail.
   * Apply filters and newest-first keyset pagination before returning a page. */
  listMail?(store: Store, query: MailQuery): Promise<MailSnapshotPage>

  getRecord<K extends EditableCollection>(
    store: Store,
    collection: K,
    recordKey: string,
  ): Promise<Snapshot<RecordTypes[K]> | null>

  /** List drafts by updatedAt descending, labels by name ascending.
   * Return current records with CIDs and collection-bound keyset pagination. */
  listRecords?<K extends EditableCollection>(
    store: Store,
    collection: K,
    query: RecordListQuery,
  ): Promise<RecordSnapshotPage<K>>

  /** Retain blobs first, then atomically enforce every plan check, write, and
   * suppression action. Existing retained blobs need not be supplied again.
   * Throw WriteConflictError only when the batch definitely did not commit. */
  commit(
    plan: StorePlan,
    blobs: AttachmentData[],
    options?: SyncRequest,
  ): Promise<void>
}

export class WriteConflictError extends AtmailError {
  constructor(
    message = 'The record changed. Refresh before trying this action again.',
  ) {
    super('WriteConflict', message)
    this.name = 'WriteConflictError'
  }
}

export interface ClientContext {
  adapter: AtmailAdapter
  store: Store
}
