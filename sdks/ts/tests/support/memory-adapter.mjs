import assert from 'node:assert/strict'
import {
  recordCid,
  validateBlob,
  WriteConflictError,
  AtmailError,
  UUID,
} from '../../dist/index.js'

const copy = (value) => structuredClone(value)
const key = (store, collection, recordKey) =>
  `${store.space}/${collection}/${recordKey}`

function position(pair, view) {
  const time =
    view === 'inbox'
      ? (pair.mail.value.received?.receivedAt ?? pair.mail.value.storedAt)
      : view === 'outbox'
        ? pair.state.value.sentAt
        : pair.mail.value.storedAt

  return { time, key: pair.mail.recordKey }
}

function comparePosition(a, b) {
  const whole =
    Math.floor(Date.parse(b.time) / 1000) -
    Math.floor(Date.parse(a.time) / 1000)

  if (whole !== 0) {
    return whole
  }

  const af = a.time.match(/\.(\d+)/)?.[1] ?? ''
  const bf = b.time.match(/\.(\d+)/)?.[1] ?? ''
  const precision = Math.max(af.length, bf.length)
  const fraction = bf
    .padEnd(precision, '0')
    .localeCompare(af.padEnd(precision, '0'))

  return fraction || (a.key === b.key ? 0 : a.key > b.key ? -1 : 1)
}

function recordPosition(snapshot, collection) {
  return {
    value:
      collection === 'network.atmail.draft'
        ? snapshot.value.updatedAt
        : snapshot.value.name,
    key: snapshot.recordKey,
  }
}

function compareRecordPosition(a, b, collection) {
  if (collection === 'network.atmail.draft') {
    return comparePosition(
      { time: a.value, key: a.key },
      { time: b.value, key: b.key },
    )
  }

  if (a.value !== b.value) {
    return a.value < b.value ? -1 : 1
  }

  return a.key === b.key ? 0 : a.key < b.key ? -1 : 1
}

// Test model for SDK orchestration, not a claim of real Spaces CAS support.
export class MemoryAdapter {
  records = new Map()
  suppression = new Map()
  deliveries = new Map()
  publications = new Map()
  blobs = new Map()
  events = []
  handles = new Map([
    ['alice.test', 'did:example:alice'],
    ['bob.test', 'did:example:bob'],
  ])
  beforePublish
  afterPublish
  beforeCommit
  afterCommit

  async resolveHandle(handle) {
    this.events.push(['resolve', handle])
    assert(this.handles.has(handle), `Unknown handle ${handle}`)

    return this.handles.get(handle)
  }

  async getDeclaration(did) {
    this.events.push(['discover', did])

    return {
      $type: 'network.atmail.declaration',
      versions: [1],
      mailbox: `at:space/${did}/network.atmail.mailbox/self`,
    }
  }

  async publishDelivery(delivery, blobs) {
    this.events.push(['publish', delivery.uri])
    await this.beforePublish?.(delivery)

    if (this.publications.has(delivery.uri)) {
      return copy(this.publications.get(delivery.uri))
    }

    for (const item of blobs) {
      await validateBlob(item.blob, item.bytes)
      this.blobs.set(item.blob.ref.$link, new Uint8Array(item.bytes))
    }

    this.deliveries.set(delivery.uri, {
      uri: delivery.uri,
      cid: delivery.cid,
      value: copy(delivery.value),
    })
    const publication = {
      uri: delivery.uri,
      cid: delivery.cid,
      confirmedAt: new Date().toISOString(),
    }
    this.publications.set(delivery.uri, publication)
    await this.afterPublish?.(delivery)

    return copy(publication)
  }

  async getDelivery(uri) {
    assert(this.deliveries.has(uri))

    return copy(this.deliveries.get(uri))
  }

  async readBlob(blob, source) {
    this.events.push(['readBlob', blob.ref.$link, source])
    const bytes = this.blobs.get(blob.ref.$link)
    assert(bytes && bytes.byteLength <= source.maxBytes)

    return new Uint8Array(bytes)
  }

  async getMail(store, recordKey) {
    if (this.suppression.get(`${store.space}/${recordKey}`) === 'deleted') {
      return { kind: 'deleted' }
    }

    const mail = this.records.get(key(store, 'network.atmail.mail', recordKey))
    const state = this.records.get(
      key(store, 'network.atmail.state', recordKey),
    )
    assert(Boolean(mail) === Boolean(state), 'pair must be atomic')

    return mail
      ? { kind: 'present', pair: copy({ mail, state }) }
      : { kind: 'absent' }
  }

  async getRecord(store, collection, recordKey) {
    return copy(this.records.get(key(store, collection, recordKey)) ?? null)
  }

  async listRecords(store, collection, query) {
    this.events.push(['listRecords', store.space, collection, query])
    const identity = JSON.stringify([store.space, collection])
    let after

    if (query.cursor !== undefined) {
      try {
        const decoded = JSON.parse(
          Buffer.from(query.cursor, 'base64url').toString(),
        )
        assert.equal(decoded.identity, identity)
        assert.equal(typeof decoded.after.value, 'string')
        assert.match(decoded.after.key, UUID)

        if (collection === 'network.atmail.draft') {
          assert(Number.isFinite(Date.parse(decoded.after.value)))
        }

        after = decoded.after
      } catch {
        throw new AtmailError('InvalidRecordCursor')
      }
    }

    const prefix = `${store.space}/${collection}/`
    const records = [...this.records]
      .filter(
        ([path, record]) =>
          path.startsWith(prefix) &&
          (!after ||
            compareRecordPosition(
              recordPosition(record, collection),
              after,
              collection,
            ) > 0),
      )
      .map(([, record]) => copy(record))
      .sort((a, b) =>
        compareRecordPosition(
          recordPosition(a, collection),
          recordPosition(b, collection),
          collection,
        ),
      )
    const items = records.slice(0, query.limit)

    if (records.length <= query.limit) {
      return { items }
    }

    const cursor = Buffer.from(
      JSON.stringify({
        identity,
        after: recordPosition(items.at(-1), collection),
      }),
    ).toString('base64url')

    return { items, cursor }
  }

  async listMail(store, query) {
    this.events.push(['listMail', store.space, query])
    const identity = JSON.stringify([store.space, query.view, query.labels])
    let after

    if (query.cursor !== undefined) {
      try {
        const decoded = JSON.parse(
          Buffer.from(query.cursor, 'base64url').toString(),
        )
        assert.equal(decoded.identity, identity)
        assert.equal(typeof decoded.after.time, 'string')
        assert.match(decoded.after.key, /^[0-9a-f]{64}$/)
        after = decoded.after
      } catch {
        throw new AtmailError('InvalidMailCursor')
      }
    }

    const pairs = []
    const prefix = `${store.space}/network.atmail.mail/`

    for (const [path, record] of this.records) {
      if (!path.startsWith(prefix)) {
        continue
      }

      const snapshot = await this.getMail(store, record.recordKey)

      if (snapshot.kind !== 'present') {
        continue
      }

      const { pair } = snapshot
      const { placement, labels } = pair.state.value
      const visible =
        query.view === 'all' ||
        (placement === query.view &&
          !labels.some((label) =>
            ['archive', 'trash', 'screen'].includes(label),
          ))

      if (
        visible &&
        query.labels.every((label) => labels.includes(label)) &&
        (!after || comparePosition(position(pair, query.view), after) > 0)
      ) {
        pairs.push(pair)
      }
    }

    pairs.sort((a, b) =>
      comparePosition(position(a, query.view), position(b, query.view)),
    )
    const items = pairs.slice(0, query.limit)

    if (pairs.length <= query.limit) {
      return { items }
    }

    // Keep the boundary in the cursor itself so deleting it cannot shift pages.
    const cursor = Buffer.from(
      JSON.stringify({
        identity,
        after: position(items.at(-1), query.view),
      }),
    ).toString('base64url')

    return { items, cursor }
  }

  async commit(plan, blobs) {
    this.events.push(['commit', copy(plan)])
    await this.beforeCommit?.(plan)

    // Prepare values asynchronously, then perform the check-and-write section
    // without awaits so concurrent test calls cannot interleave within it.
    const writes = await Promise.all(
      plan.writes.map(async (write) =>
        write.action === 'delete'
          ? write
          : { ...write, cid: await recordCid(write.value) },
      ),
    )

    for (const item of blobs) {
      await validateBlob(item.blob, item.bytes)
      this.blobs.set(item.blob.ref.$link, new Uint8Array(item.bytes))
    }

    for (const required of plan.requiredBlobs) {
      assert(this.blobs.has(required.ref.$link), 'required blob not retained')
    }

    for (const check of plan.checks) {
      const current = this.records.get(
        key(plan.store, check.collection, check.recordKey),
      )

      if ((current?.cid ?? null) !== check.expected) {
        throw new WriteConflictError()
      }
    }

    const suppressionKey = `${plan.store.space}/${plan.checks[0].recordKey}`

    if (
      plan.suppression &&
      this.suppression.get(suppressionKey) === 'deleted'
    ) {
      throw new WriteConflictError()
    }

    for (const write of writes) {
      if (write.action === 'delete') {
        this.records.delete(key(plan.store, write.collection, write.recordKey))
      } else {
        this.records.set(
          key(plan.store, write.value.$type, write.recordKey),
          copy({
            recordKey: write.recordKey,
            value: write.value,
            cid: write.cid,
          }),
        )
      }
    }

    if (plan.suppression) {
      this.suppression.set(suppressionKey, plan.suppression.remember)
    }

    await this.afterCommit?.(plan)
  }
}
