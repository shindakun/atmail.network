import {
  isValidDid,
  isValidNsid,
  isValidRecordKey,
  isValidTid,
} from '@atproto/syntax'
import type { ClientContext } from './internal/adapter.js'
import { WriteConflictError } from './internal/adapter.js'
import { abortable, delay } from './cancellation.js'
import type { ReceiveResult } from './client.js'
import { recordCid } from './encoding.js'
import { requireRule } from './errors.js'
import type { MailItem } from './mail-item.js'
import type {
  MailboxOperation,
  MailboxSource,
  MailboxWriter,
} from './mailbox-source.js'
import {
  DeliveryNotFoundError,
  MailboxRepoNotFoundError,
  RepoHistoryUnavailableError,
} from './mailbox-source.js'
import { inspectDelivery } from './receive.js'
import type { AuthenticatedDelivery } from './receive.js'
import type { MailPair } from './send.js'
import { validateAtmail, type Limits } from './validation.js'

const WRITER_HISTORY_MS = 72 * 60 * 60 * 1000
const DEFAULT_POLL_INTERVAL_MS = 30_000

/** Local optimization only. Mail and deletion suppression remain authoritative. */
export interface MailboxCheckpoint {
  version: 1
  mailbox: string
  store: string
  /** Last completely processed writer-set update. */
  spaceCursor?: string
  lastSyncedAt?: string
  writers: Record<string, string>
}

export interface MailboxProgressStore {
  load(
    mailbox: string,
    options?: { signal?: AbortSignal },
  ): Promise<MailboxCheckpoint | null>
  save(
    checkpoint: MailboxCheckpoint,
    options?: { signal?: AbortSignal },
  ): Promise<void>
}

export interface RejectedDelivery {
  uri: string
  error: unknown
}

export interface MailboxSyncOptions {
  signal?: AbortSignal
  /** Re-enumerate writers and fetch full snapshots, including unchanged repos. */
  full?: boolean
  read?: boolean
  labels?: string[]
  /** Invalid Atmail records are skipped; IO/integrity failures stop the scan. */
  onRejected?: (delivery: RejectedDelivery) => void | Promise<void>
}

export interface MailboxWatchOptions extends MailboxSyncOptions {
  /** Poll even with notifications, to recover from a missed wakeup. Default 30s. */
  pollIntervalMs?: number
}

export interface MailboxSyncResult {
  received: number
  duplicates: number
  alreadyDeleted: number
  rejected: number
  unavailable: number
}

interface SyncContext extends ClientContext {
  mailbox: string
  limits?: Partial<Limits>
  progress?: MailboxProgressStore
  retain: (candidate: MailPair, signal?: AbortSignal) => Promise<ReceiveResult>
}

/** Kept separate from the application API so cursors and notification plumbing
 * never become arguments to send(), receive(), or ordinary mail actions. */
export class MailboxSynchronizer {
  #context: SyncContext
  #checkpoint?: MailboxCheckpoint
  #busy = false

  constructor(context: SyncContext) {
    this.#context = context
  }

  async sync(options: MailboxSyncOptions = {}): Promise<MailboxSyncResult> {
    this.claim()

    try {
      const iterator = this.scan(this.source(), options)
      let next = await iterator.next()

      while (!next.done) {
        next = await iterator.next()
      }

      return next.value
    } finally {
      this.#busy = false
    }
  }

  async *watch(options: MailboxWatchOptions = {}): AsyncGenerator<MailItem> {
    this.claim()
    const interval = options.pollIntervalMs ?? DEFAULT_POLL_INTERVAL_MS

    try {
      requireRule(
        Number.isSafeInteger(interval) &&
          interval > 0 &&
          interval <= 2_147_483_647,
        'InvalidPollInterval',
      )
      const source = this.source()
      await this.load(options.signal)
      let full = options.full

      while (!options.signal?.aborted) {
        const wakeController = new AbortController()
        const abort = () => wakeController.abort(options.signal?.reason)
        options.signal?.addEventListener('abort', abort, { once: true })

        // Listen before scanning so an update during catch-up can wake the next
        // pass. The timer also covers dropped notifications and registration gaps.
        const waits = [delay(interval, wakeController.signal)]

        if (source.waitForUpdate) {
          waits.push(
            abortable(wakeController.signal, () =>
              source.waitForUpdate!(this.#context.mailbox, {
                after: this.#checkpoint?.spaceCursor,
                signal: wakeController.signal,
              }),
            ),
          )
        }

        // Attach the rejection handler now: the consumer may pause at a yield.
        const wake = Promise.race(waits).then(
          () => ({ ok: true as const }),
          (error) => ({ ok: false as const, error }),
        )

        try {
          yield* this.scan(source, { ...options, full })
          full = false
          const outcome = await wake

          if (!outcome.ok) {
            throw outcome.error
          }
        } finally {
          wakeController.abort()
          options.signal?.removeEventListener('abort', abort)
        }
      }
    } catch (error) {
      if (!options.signal?.aborted) {
        throw error
      }
    } finally {
      this.#busy = false
    }
  }

  private claim(): void {
    requireRule(!this.#busy, 'MailboxSyncInProgress')
    this.#busy = true
  }

  private source(): MailboxSource {
    const source = this.#context.adapter.mailboxSync
    requireRule(
      source,
      'MailboxSyncUnavailable',
      'The adapter must provide mailboxSync to discover deliveries.',
    )

    return source
  }

  private async load(signal?: AbortSignal): Promise<void> {
    signal?.throwIfAborted()

    if (this.#checkpoint) {
      return
    }

    const loaded = await abortable(
      signal,
      async () =>
        this.#context.progress?.load(this.#context.mailbox, { signal }) ?? null,
    )
    const checkpoint = loaded ?? {
      version: 1,
      mailbox: this.#context.mailbox,
      store: this.#context.store.space,
      writers: {},
    }
    requireRule(
      checkpoint.version === 1 &&
        checkpoint.mailbox === this.#context.mailbox &&
        checkpoint.store === this.#context.store.space,
      'InvalidMailboxCheckpoint',
    )
    requireRule(
      checkpoint.writers &&
        typeof checkpoint.writers === 'object' &&
        !Array.isArray(checkpoint.writers),
      'InvalidMailboxCheckpoint',
    )

    for (const [repo, revision] of Object.entries(checkpoint.writers)) {
      requireRule(
        isValidDid(repo) && validRevision(revision),
        'InvalidMailboxCheckpoint',
      )
    }

    requireRule(
      checkpoint.spaceCursor === undefined ||
        validRevision(checkpoint.spaceCursor),
      'InvalidMailboxCheckpoint',
    )
    requireRule(
      checkpoint.lastSyncedAt === undefined ||
        Number.isFinite(Date.parse(checkpoint.lastSyncedAt)),
      'InvalidMailboxCheckpoint',
    )
    this.#checkpoint = structuredClone(checkpoint)
  }

  private async save(
    checkpoint: MailboxCheckpoint,
    signal?: AbortSignal,
  ): Promise<void> {
    signal?.throwIfAborted()
    // Await durable progress before publishing it in memory. Replaying a
    // partially processed repo is safe because retained mail deduplicates it.
    await abortable(signal, async () =>
      this.#context.progress?.save(structuredClone(checkpoint), { signal }),
    )
    this.#checkpoint = structuredClone(checkpoint)
    signal?.throwIfAborted()
  }

  private async *scan(
    source: MailboxSource,
    options: MailboxSyncOptions,
  ): AsyncGenerator<MailItem, MailboxSyncResult> {
    await validateAtmail(
      {
        $type: 'network.atmail.state',
        placement: 'inbox',
        read: options.read ?? false,
        labels: options.labels ?? [],
      },
      { recordKey: '0'.repeat(64) },
    )
    await this.load(options.signal)
    const checkpoint = structuredClone(this.#checkpoint!)
    const startedAt = Date.now()
    const lastSync = checkpoint.lastSyncedAt
      ? Date.parse(checkpoint.lastSyncedAt)
      : 0
    const enumerateAll =
      options.full ||
      !checkpoint.spaceCursor ||
      !lastSync ||
      startedAt - lastSync >= WRITER_HISTORY_MS ||
      lastSync > startedAt
    let cursor = enumerateAll ? undefined : checkpoint.spaceCursor
    let lastSpaceRev = enumerateAll ? undefined : checkpoint.spaceCursor
    const seenCursors = new Set<string>()
    const seenWriters = new Set<string>()
    const result: MailboxSyncResult = {
      received: 0,
      duplicates: 0,
      alreadyDeleted: 0,
      rejected: 0,
      unavailable: 0,
    }

    do {
      options.signal?.throwIfAborted()

      if (cursor !== undefined) {
        requireRule(!seenCursors.has(cursor), 'InvalidSyncCursor')
        seenCursors.add(cursor)
      }

      const page = await abortable(options.signal, () =>
        source.listWriters(this.#context.mailbox, {
          cursor,
          signal: options.signal,
        }),
      )
      requireRule(
        Array.isArray(page.writers) &&
          (page.cursor === undefined || validRevision(page.cursor)),
        'InvalidWriterPage',
      )

      for (const writer of page.writers) {
        validateWriter(writer)
        requireRule(
          lastSpaceRev === undefined || writer.spaceRev > lastSpaceRev,
          'InvalidWriterOrder',
        )
        seenWriters.add(writer.repo)

        if (writer.removed) {
          delete checkpoint.writers[writer.repo]
        } else if (
          options.full ||
          checkpoint.writers[writer.repo] !== writer.repoRev
        ) {
          const since = options.full
            ? undefined
            : checkpoint.writers[writer.repo]
          checkpoint.writers[writer.repo] = yield* this.syncRepo(
            source,
            writer,
            since,
            options,
            result,
          )
        }

        lastSpaceRev = writer.spaceRev
        // Only per-repo progress moves here. The space cursor remains at the
        // previous complete pass until every discovered writer is processed.
        await this.save(checkpoint, options.signal)
      }

      if (page.cursor !== undefined) {
        requireRule(
          page.writers.length > 0 && page.cursor === lastSpaceRev,
          'InvalidSyncCursor',
        )
      }

      cursor = page.cursor
    } while (cursor !== undefined)

    if (enumerateAll) {
      for (const repo of Object.keys(checkpoint.writers)) {
        if (!seenWriters.has(repo)) {
          delete checkpoint.writers[repo]
        }
      }
    }

    checkpoint.spaceCursor = lastSpaceRev
    checkpoint.lastSyncedAt = new Date(startedAt).toISOString()
    await this.save(checkpoint, options.signal)

    return result
  }

  private async *syncRepo(
    source: MailboxSource,
    writer: MailboxWriter & { removed?: false },
    since: string | undefined,
    options: MailboxSyncOptions,
    result: MailboxSyncResult,
  ): AsyncGenerator<MailItem, string> {
    try {
      if (since) {
        try {
          const revision = yield* this.syncOperations(
            source,
            writer.repo,
            since,
            options,
            result,
          )
          requireRule(revision >= writer.repoRev, 'RepoBehindAnnouncement')

          return revision
        } catch (error) {
          if (!(error instanceof RepoHistoryUnavailableError)) {
            throw error
          }
        }
      }

      const snapshot = await abortable(options.signal, () =>
        source.getRepo(this.#context.mailbox, writer.repo, {
          signal: options.signal,
        }),
      )
      this.validateRepo(snapshot, writer.repo)
      requireRule(snapshot.revision >= writer.repoRev, 'RepoBehindAnnouncement')
      const records = toAsyncIterator(snapshot.records)

      try {
        while (true) {
          const next = await abortable(options.signal, () => records.next())

          if (next.done) {
            break
          }

          const mail = await this.importRecord(
            writer.repo,
            next.value,
            options,
            result,
          )

          if (mail) {
            yield mail
          }
        }
      } finally {
        await closeIterator(records, options.signal)
      }

      return snapshot.revision
    } catch (error) {
      if (error instanceof MailboxRepoNotFoundError) {
        return writer.repoRev
      }

      throw error
    }
  }

  private async *syncOperations(
    source: MailboxSource,
    repo: string,
    since: string,
    options: MailboxSyncOptions,
    result: MailboxSyncResult,
  ): AsyncGenerator<MailItem, string> {
    let cursor: string | undefined
    const seen = new Set<string>()
    let revision: string | undefined

    do {
      const page = await abortable(options.signal, () =>
        source.listRepoOps(this.#context.mailbox, repo, {
          since,
          cursor,
          signal: options.signal,
        }),
      )
      this.validateRepo(page, repo)
      requireRule(Array.isArray(page.operations), 'InvalidRepoPage')
      requireRule(
        revision === undefined || revision <= page.revision,
        'RepoRevisionWentBackwards',
      )
      revision = page.revision

      for (const operation of page.operations) {
        const mail = await this.importRecord(repo, operation, options, result)

        if (mail) {
          yield mail
        }
      }

      cursor = page.cursor

      if (cursor !== undefined) {
        requireRule(
          typeof cursor === 'string' && cursor.length > 0 && !seen.has(cursor),
          'InvalidSyncCursor',
        )
        seen.add(cursor)
      }
    } while (cursor !== undefined)

    return revision
  }

  private validateRepo(
    value: { space: string; repo: string; revision: string },
    repo: string,
  ): void {
    requireRule(
      value.space === this.#context.mailbox &&
        value.repo === repo &&
        validRevision(value.revision),
      'InvalidRepoIdentity',
    )
  }

  private async importRecord(
    repo: string,
    record: MailboxOperation,
    options: MailboxSyncOptions,
    result: MailboxSyncResult,
  ): Promise<MailItem | undefined> {
    options.signal?.throwIfAborted()
    requireRule(
      isValidNsid(record.collection) && isValidRecordKey(record.rkey),
      'InvalidRecordPath',
    )

    if (
      record.collection !== 'network.atmail.delivery' ||
      record.cid === null
    ) {
      return
    }

    const uri = `${this.#context.mailbox}/${repo}/${record.collection}/${record.rkey}`
    let delivery: AuthenticatedDelivery

    if (record.value === undefined) {
      try {
        delivery = await abortable(options.signal, () =>
          this.#context.adapter.getDelivery(uri, { signal: options.signal }),
        )
      } catch (error) {
        if (error instanceof DeliveryNotFoundError) {
          result.unavailable++

          return
        }

        throw error
      }
    } else {
      delivery = { uri, cid: record.cid, value: record.value }
    }

    requireRule(delivery.uri === uri, 'DeliveryUriMismatch')
    requireRule(
      (await recordCid(delivery.value)) === delivery.cid,
      'DeliveryCidMismatch',
    )
    let candidate: MailPair

    try {
      candidate = await inspectDelivery(delivery, {
        ownerDid: this.#context.store.ownerDid,
        mailbox: this.#context.mailbox,
        limits: this.#context.limits,
        read: options.read,
        labels: options.labels,
      })
    } catch (error) {
      result.rejected++
      await abortable(options.signal, async () =>
        options.onRejected?.({ uri, error }),
      )

      return
    }

    let outcome: ReceiveResult

    try {
      outcome = await this.#context.retain(candidate, options.signal)
    } catch (error) {
      if (!(error instanceof WriteConflictError)) {
        throw error
      }

      // Import may race another importer or deletion. Re-read and reconcile the
      // same validated envelope once; this never rebases a user's state edit.
      outcome = await this.#context.retain(candidate, options.signal)
    }

    options.signal?.throwIfAborted()

    if (outcome.status === 'received') {
      result.received++

      return outcome.mail
    }

    if (outcome.status === 'duplicate') {
      result.duplicates++
    } else {
      result.alreadyDeleted++
    }
  }
}

function validRevision(value: unknown): value is string {
  return isValidTid(value)
}

function validateWriter(writer: MailboxWriter): void {
  requireRule(
    isValidDid(writer.repo) &&
      validRevision(writer.spaceRev) &&
      (writer.removed === true || validRevision(writer.repoRev)),
    'InvalidWriterPage',
  )
}

function toAsyncIterator<T>(
  items: Iterable<T> | AsyncIterable<T>,
): AsyncIterator<T> {
  if (Symbol.asyncIterator in items) {
    return items[Symbol.asyncIterator]()
  }

  const iterator = items[Symbol.iterator]()

  return {
    next: async () => iterator.next(),
    return: async () => iterator.return?.() ?? { done: true, value: undefined },
  }
}

async function closeIterator<T>(
  iterator: AsyncIterator<T>,
  signal?: AbortSignal,
): Promise<void> {
  const closing = iterator.return?.()

  if (signal?.aborted) {
    // A provider ignoring cancellation must not keep the watcher alive while
    // its pending next() completes. Still request cleanup and observe failure.
    void closing?.catch(() => {})

    return
  }

  await closing
}
