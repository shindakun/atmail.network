import assert from 'node:assert/strict'
import {
  DeliveryNotFoundError,
  MailboxRepoNotFoundError,
  RepoHistoryUnavailableError,
  parseSpaceAddress,
  recordCid,
} from '../../dist/index.js'
import { MemoryAdapter } from './memory-adapter.mjs'

export const mailbox = (did) => `at:space/${did}/network.atmail.mailbox/self`

export const store = (did) => `at:space/${did}/network.atmail.store/self`

export function revision(number) {
  const alphabet = '234567abcdefghijklmnopqrstuvwxyz'
  let value = ''

  do {
    value = alphabet[number % 32] + value
    number = Math.floor(number / 32)
  } while (number)

  return value.padStart(13, '2')
}

export class MailboxModel {
  mailbox
  writers = new Map()
  repos = new Map()
  calls = []
  sequence = 0
  writerPageSize = 2
  operationPageSize = 2
  pageSnapshots = new Map()
  listeners = new Set()
  notifications = true
  beforeWriters
  beforeSnapshot
  beforeOperations
  missingValues = false

  constructor(space) {
    this.mailbox = space
  }

  put(repo, record) {
    const state = this.repos.get(repo) ?? {
      revision: undefined,
      records: new Map(),
      history: [],
      revisions: new Set(),
    }
    const rev = revision(++this.sequence)
    const key = `${record.collection}/${record.rkey}`

    if (record.cid === null) {
      state.records.delete(key)
    } else {
      state.records.set(key, structuredClone(record))
    }

    state.revision = rev
    state.revisions.add(rev)
    state.history.push({ revision: rev, operation: structuredClone(record) })
    this.repos.set(repo, state)
    this.writers.set(repo, { repo, repoRev: rev, spaceRev: rev })
    this.notify()
  }

  removeWriter(repo, garbageCollect = false) {
    const spaceRev = revision(++this.sequence)
    this.writers.set(repo, { repo, spaceRev, removed: true })

    if (garbageCollect) {
      this.writers.delete(repo)
    }

    this.notify()
  }

  forgetHistory(repo) {
    const state = this.repos.get(repo)
    state.history = []
    state.revisions = new Set([state.revision])
  }

  async listWriters(space, options) {
    assert.equal(space, this.mailbox)
    this.calls.push(['writers', structuredClone({ cursor: options.cursor })])
    await this.beforeWriters?.(options)
    const writers = [...this.writers.values()]
      .filter((writer) => !options.cursor || writer.spaceRev > options.cursor)
      .sort((a, b) => (a.spaceRev < b.spaceRev ? -1 : 1))
      .slice(0, this.writerPageSize)

    return {
      writers: structuredClone(writers),
      cursor: writers.length ? writers.at(-1).spaceRev : undefined,
    }
  }

  async getRepo(space, repo, options) {
    assert.equal(space, this.mailbox)
    this.calls.push(['snapshot', repo])
    await this.beforeSnapshot?.(repo, options)
    const state = this.repos.get(repo)

    if (!state) {
      throw new MailboxRepoNotFoundError()
    }

    return {
      space,
      repo,
      revision: state.revision,
      records: structuredClone([...state.records.values()]),
    }
  }

  async listRepoOps(space, repo, options) {
    assert.equal(space, this.mailbox)
    this.calls.push([
      'operations',
      repo,
      { since: options.since, cursor: options.cursor },
    ])
    await this.beforeOperations?.(repo, options)
    const state = this.repos.get(repo)

    if (!state) {
      throw new MailboxRepoNotFoundError()
    }

    if (!state.revisions.has(options.since)) {
      throw new RepoHistoryUnavailableError()
    }

    let revisionValue
    let operations
    let offset = 0

    if (options.cursor) {
      const cached = this.pageSnapshots.get(options.cursor)
      assert(cached)
      ;({ revisionValue, operations, offset } = cached)
    } else {
      revisionValue = state.revision
      operations = state.history
        .filter((entry) => entry.revision > options.since)
        .map((entry) => entry.operation)
    }

    const page = structuredClone(
      operations.slice(offset, offset + this.operationPageSize),
    )
    const nextOffset = offset + page.length
    let cursor

    if (nextOffset < operations.length) {
      cursor = `${repo}/${revisionValue}/${nextOffset}`
      this.pageSnapshots.set(cursor, {
        revisionValue,
        operations,
        offset: nextOffset,
      })
    }

    if (this.missingValues) {
      for (const operation of page) {
        delete operation.value
      }
    }

    return { space, repo, revision: revisionValue, operations: page, cursor }
  }

  waitForUpdate(space, { after, signal }) {
    assert.equal(space, this.mailbox)
    this.calls.push(['wait', after])
    signal.throwIfAborted()

    if (
      this.notifications &&
      this.sequence &&
      (!after || revision(this.sequence) > after)
    ) {
      return Promise.resolve()
    }

    return new Promise((resolve, reject) => {
      const finish = () => {
        this.listeners.delete(listener)
        signal.removeEventListener('abort', abort)
        resolve()
      }

      const abort = () => {
        this.listeners.delete(listener)
        reject(signal.reason)
      }

      const listener = { finish }
      this.listeners.add(listener)
      signal.addEventListener('abort', abort, { once: true })
    })
  }

  notify() {
    if (this.notifications) {
      for (const listener of this.listeners) {
        listener.finish()
      }
    }
  }
}

export class SyncAdapter extends MemoryAdapter {
  mailboxSync

  constructor(did) {
    super()
    this.mailboxSync = new MailboxModel(mailbox(did))
  }

  async publishDelivery(delivery, blobs) {
    const exists = this.deliveries.has(delivery.uri)
    const publication = await super.publishDelivery(delivery, blobs)

    if (!exists && delivery.recipient.mailbox === this.mailboxSync.mailbox) {
      const address = parseSpaceAddress(delivery.uri, true)
      this.mailboxSync.put(address.writer, {
        collection: address.collection,
        rkey: address.rkey,
        cid: delivery.cid,
        value: delivery.value,
      })
    }

    return publication
  }

  async getDelivery(uri) {
    this.events.push(['getDelivery', uri])

    if (!this.deliveries.has(uri)) {
      throw new DeliveryNotFoundError()
    }

    return super.getDelivery(uri)
  }

  async addRecord(repo, collection, rkey, value) {
    this.mailboxSync.put(repo, {
      collection,
      rkey,
      value,
      cid: await recordCid(value),
    })
  }
}

export class ProgressMemory {
  value = null
  saves = []
  beforeSave

  async load() {
    return structuredClone(this.value)
  }

  async save(value) {
    await this.beforeSave?.(value)
    this.value = structuredClone(value)
    this.saves.push(structuredClone(value))
  }
}
