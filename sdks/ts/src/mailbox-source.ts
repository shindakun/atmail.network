import { AtmailError } from './errors.js'

export interface SyncRequest {
  signal?: AbortSignal
}

export type MailboxWriter =
  | { repo: string; repoRev: string; spaceRev: string; removed?: false }
  | { repo: string; spaceRev: string; removed: true }

export interface MailboxWritersPage {
  writers: MailboxWriter[]
  /** Next listWriters page cursor; omit when this enumeration is complete. */
  cursor?: string
}

export interface MailboxRecord {
  collection: string
  rkey: string
  cid: string
  value: unknown
}

export interface MailboxRepo {
  space: string
  repo: string
  revision: string
  /** An authenticated, verified snapshot. May be streamed from local storage. */
  records: Iterable<MailboxRecord> | AsyncIterable<MailboxRecord>
}

export interface MailboxOperation {
  collection: string
  rkey: string
  /** Null means transport deletion; it never deletes retained mail. */
  cid: string | null
  value?: unknown
}

export interface MailboxOperationsPage {
  space: string
  repo: string
  /** Verified revision reached after the final page of this delta. */
  revision: string
  operations: MailboxOperation[]
  cursor?: string
}

/** Authenticated Spaces reads used by the SDK's mailbox sync engine.
 * This is an adapter interface, not a new network protocol. */
export interface MailboxSource {
  /** Authorize/renew the mailbox credential and enumerate its writer set.
   * With a cursor, list updates after that space revision. */
  listWriters(
    mailbox: string,
    options: SyncRequest & { cursor?: string },
  ): Promise<MailboxWritersPage>

  /** Fetch and verify getRepo's full STAR snapshot, including MAC and digest. */
  getRepo(
    mailbox: string,
    repo: string,
    options: SyncRequest,
  ): Promise<MailboxRepo>

  /** Fetch authenticated listRepoOps pages and verify continuity from since.
   * Missing history or lost verification state throws RepoHistoryUnavailableError. */
  listRepoOps(
    mailbox: string,
    repo: string,
    options: SyncRequest & { since: string; cursor?: string },
  ): Promise<MailboxOperationsPage>

  /** Optional best-effort wakeup, backed by a registered callback or forwarding
   * service. It must honor cancellation. Polling remains the recovery path. */
  waitForUpdate?(
    mailbox: string,
    options: { after?: string; signal: AbortSignal },
  ): Promise<void>
}

export class RepoHistoryUnavailableError extends AtmailError {
  constructor(
    message = 'Incremental history is unavailable; fetch a full repository snapshot.',
  ) {
    super('RepoHistoryUnavailable', message)
    this.name = 'RepoHistoryUnavailableError'
  }
}

/** A nonexistent or garbage-collected empty repository is an empty source. */
export class MailboxRepoNotFoundError extends AtmailError {
  constructor() {
    super('MailboxRepoNotFound')
    this.name = 'MailboxRepoNotFoundError'
  }
}

/** A delivery removed before its current value could be fetched. */
export class DeliveryNotFoundError extends AtmailError {
  constructor() {
    super('DeliveryNotFound')
    this.name = 'DeliveryNotFoundError'
  }
}
