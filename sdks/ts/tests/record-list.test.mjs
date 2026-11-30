import { AtmailClientCore as AtmailClient } from '../dist/internal/client.js'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  SavedDraft,
  MailLabel,
  WriteConflictError,
  recordCid,
} from '../dist/index.js'
import { MemoryAdapter } from './support/memory-adapter.mjs'

const alice = 'did:example:alice'
const bob = 'did:example:bob'
const store = (did = alice) => `at:space/${did}/network.atmail.store/self`
const clientFor = (adapter, did = alice) =>
  new AtmailClient({
    adapter,
    did,
    store: store(did),
    mailbox: `at:space/${did}/network.atmail.mailbox/self`,
  })
const collectionFor = (kind) =>
  kind === 'drafts' ? 'network.atmail.draft' : 'network.atmail.label'
const id = (item) => (item instanceof SavedDraft ? item.recordKey : item.id)
const ids = (page) => page.items.map(id)

async function create(client, kind, name = 'Work') {
  return kind === 'drafts'
    ? client.drafts.create({ to: [bob], subject: name, text: 'Hello' })
    : client.labels.create(name)
}

async function setUpdatedAt(adapter, draft, time) {
  const snapshot = adapter.records.get(
    `${store()}/network.atmail.draft/${draft.recordKey}`,
  )
  snapshot.value.updatedAt = time
  snapshot.cid = await recordCid(snapshot.value)
}

for (const kind of ['drafts', 'labels']) {
  test(`${kind} listing returns actionable objects, isolates the store, and works after restart`, async () => {
    const adapter = new MemoryAdapter()
    const client = clientFor(adapter)
    const other = clientFor(adapter, bob)
    const own = await create(client, kind)
    await create(other, kind, 'Other account')
    await create(
      client,
      kind === 'drafts' ? 'labels' : 'drafts',
      'Other collection',
    )
    adapter.events = []
    adapter.getRecord = async () => {
      throw new Error('Listing must not refetch each record')
    }

    const page = await clientFor(adapter)[kind].list()
    assert.deepEqual(ids(page), [id(own)])
    assert(
      page.items[0] instanceof (kind === 'drafts' ? SavedDraft : MailLabel),
    )
    assert.equal(page.cursor, undefined)
    assert.equal(adapter.events.length, 1)
    assert.deepEqual(adapter.events[0].slice(0, 3), [
      'listRecords',
      store(),
      collectionFor(kind),
    ])
    assert.equal(adapter.events[0][3].limit, 50)

    if (kind === 'drafts') {
      await page.items[0].update({ subject: 'Edited' })
      assert.equal(page.items[0].value.contents.subject, 'Edited')
    } else {
      await page.items[0].rename('Edited')
      await page.items[0].setColor('#123abc')
      assert.equal(page.items[0].name, 'Edited')
      assert.equal(page.items[0].color, '#123abc')
    }

    assert.equal(id(page.items[0]), id(own))
    const stale = (await client[kind].list()).items[0]

    if (kind === 'drafts') {
      await page.items[0].update({ subject: 'Again' })
    } else {
      await page.items[0].rename('Again')
    }

    await assert.rejects(stale.delete(), WriteConflictError)
    await page.items[0].delete()
    assert.deepEqual(await client[kind].list(), { items: [] })
  })

  test(`${kind} pagination survives inserts and boundary deletion and binds the cursor to store and collection`, async () => {
    const adapter = new MemoryAdapter()
    const client = clientFor(adapter)
    const records = []

    for (const [index, name] of ['B', 'D', 'F', 'H', 'J'].entries()) {
      const record = await create(client, kind, name)
      records.push(record)

      if (kind === 'drafts') {
        await setUpdatedAt(adapter, record, `2026-11-28T18:00:0${index}Z`)
      }
    }

    const expected = kind === 'drafts' ? [...records].reverse() : records
    const first = await client[kind].list({ limit: 2 })
    assert.deepEqual(ids(first), expected.slice(0, 2).map(id))
    await first.items[1].delete()
    const newest = await create(client, kind, 'A')

    if (kind === 'drafts') {
      await setUpdatedAt(adapter, newest, '2026-11-29T18:00:00Z')
    }

    const next = await client[kind].list({ limit: 1, cursor: first.cursor })
    assert.deepEqual(ids(next), [id(expected[2])])
    const last = await client[kind].list({ limit: 2, cursor: next.cursor })
    assert.deepEqual(ids(last), expected.slice(3).map(id))
    assert.equal(last.cursor, undefined)
    assert.equal(ids(await client[kind].list())[0], id(newest))
    const otherKind = kind === 'drafts' ? 'labels' : 'drafts'
    await assert.rejects(client[otherKind].list({ cursor: first.cursor }), {
      code: 'InvalidRecordCursor',
    })
    await assert.rejects(
      clientFor(adapter, bob)[kind].list({ cursor: first.cursor }),
      { code: 'InvalidRecordCursor' },
    )
    await assert.rejects(client[kind].list({ cursor: 'malformed' }), {
      code: 'InvalidRecordCursor',
    })
  })

  test(`${kind} listing rejects invalid input before IO and propagates unsupported adapters and failures`, async () => {
    const adapter = new MemoryAdapter()
    const client = clientFor(adapter)

    for (const limit of [0, -1, 101, 1.5, NaN, Infinity, '50']) {
      await assert.rejects(client[kind].list({ limit }), {
        code: 'InvalidRecordLimit',
      })
    }

    for (const cursor of ['', 42]) {
      await assert.rejects(client[kind].list({ cursor }), {
        code: 'InvalidRecordCursor',
      })
    }

    assert.equal(adapter.events.length, 0)
    assert.deepEqual(await client[kind].list(), { items: [] })
    adapter.listRecords = undefined
    await assert.rejects(client[kind].list(), {
      code: 'RecordListingUnavailable',
    })
    const failure = new Error('Private store unavailable')
    adapter.listRecords = async () => {
      throw failure
    }

    await assert.rejects(client[kind].list(), (error) => error === failure)
  })

  test(`${kind} listing validates record types, CIDs, uniqueness, page order, and cursors`, async () => {
    const adapter = new MemoryAdapter()
    const client = clientFor(adapter)

    for (const name of ['B', 'C', 'D']) {
      await create(client, kind, name)
    }

    const base = await adapter.listRecords(
      { ownerDid: alice, space: store() },
      collectionFor(kind),
      { limit: 3 },
    )
    const otherKind = kind === 'drafts' ? 'labels' : 'drafts'
    const other = await create(client, otherKind)
    const wrongType = await adapter.getRecord(
      { ownerDid: alice, space: store() },
      collectionFor(otherKind),
      id(other),
    )

    for (const [change, code] of [
      [
        (page) => {
          page.items[0].cid = 'wrong'
        },
        'SnapshotCidMismatch',
      ],
      [
        (page) => {
          page.items[0] = wrongType
        },
        'UnexpectedType',
      ],
      [
        (page) => {
          page.items[1] = page.items[0]
        },
        'DuplicateRecord',
      ],
      [
        (page) => {
          page.items.reverse()
        },
        'InvalidRecordOrder',
      ],
      [
        (page) => {
          page.items.push(...page.items)
        },
        'InvalidRecordPage',
      ],
      [
        (page) => {
          page.cursor = ''
        },
        'InvalidRecordCursor',
      ],
      [
        (page) => {
          page.cursor = 'same'
        },
        'InvalidRecordCursor',
      ],
      [
        (page) => {
          page.items = []
          page.cursor = 'next'
        },
        'InvalidRecordCursor',
      ],
    ]) {
      adapter.listRecords = async () => {
        const page = structuredClone(base)
        change(page)

        return page
      }

      await assert.rejects(client[kind].list({ limit: 3, cursor: 'same' }), {
        code,
      })
    }
  })

  test(
    `${kind} listing cancels even when the adapter ignores the signal`,
    { timeout: 2000 },
    async () => {
      const adapter = new MemoryAdapter()
      const client = clientFor(adapter)
      const stopped = new AbortController()
      stopped.abort()
      await assert.rejects(client[kind].list({ signal: stopped.signal }), {
        name: 'AbortError',
      })
      assert.equal(adapter.events.length, 0)
      let started
      const requested = new Promise((resolve) => {
        started = resolve
      })
      const controller = new AbortController()
      adapter.listRecords = async (_store, _collection, query) => {
        assert.equal(query.signal, controller.signal)
        started()

        return new Promise(() => {})
      }

      const pending = client[kind].list({ signal: controller.signal })
      await requested
      controller.abort()
      await assert.rejects(pending, { name: 'AbortError' })
    },
  )
}

test('draft ordering preserves fractional precision and breaks equal-instant ties by descending UUID', async () => {
  const adapter = new MemoryAdapter()
  const client = clientFor(adapter)
  const drafts = []
  const dates = [
    '2026-11-28T18:00:00.0002Z',
    '2026-11-28T18:00:00.0001Z',
    '2026-11-28T10:00:00.000200-08:00',
    '2026-11-28T18:00:00.0003Z',
  ]

  for (const date of dates) {
    const draft = await client.drafts.create()
    drafts.push(draft)
    await setUpdatedAt(adapter, draft, date)
  }

  const first = await client.drafts.list({ limit: 2 })
  const next = await client.drafts.list({ cursor: first.cursor })
  const tied = [drafts[0].recordKey, drafts[2].recordKey].sort().reverse()
  assert.deepEqual(
    [...ids(first), ...ids(next)],
    [id(drafts[3]), ...tied, id(drafts[1])],
  )
  assert.equal(next.cursor, undefined)
})

test('label ordering is case-sensitive string order with ascending UUID ties; fixed labels are not synthesized', async () => {
  const adapter = new MemoryAdapter()
  const client = clientFor(adapter)
  assert.deepEqual(await client.labels.list(), { items: [] })
  const labels = []

  for (const name of ['work', '😀', 'Work', 'é', 'Work', 'archive']) {
    labels.push(await client.labels.create(name))
  }

  const first = await client.labels.list({ limit: 1 })
  const rest = await client.labels.list({ cursor: first.cursor })
  const names = [...first.items, ...rest.items].map((label) => label.name)
  assert.deepEqual(names, ['Work', 'Work', 'archive', 'work', 'é', '😀'])
  assert.deepEqual(
    [...ids(first), ids(rest)[0]],
    [labels[2].id, labels[4].id].sort(),
  )
  assert(
    !ids(rest).includes('archive'),
    'a custom label named archive still has its UUID',
  )
})

test('a listed draft can send retained attachments without being claimed or deleted', async () => {
  const adapter = new MemoryAdapter()
  const client = clientFor(adapter)
  const original = await client.drafts.create({
    to: [bob],
    text: 'Notes',
    attachments: [
      {
        name: 'notes.txt',
        mimeType: 'text/plain',
        bytes: new TextEncoder().encode('notes'),
      },
    ],
  })
  adapter.events = []
  const draft = (await client.drafts.list()).items[0]
  assert.equal(
    adapter.events.filter(([event]) => event === 'readBlob').length,
    0,
  )
  assert.deepEqual(draft.value.attachments, original.value.attachments)
  const result = await draft.send()
  assert.equal(result.status, 'sent')
  assert.equal(
    adapter.events.filter(([event]) => event === 'readBlob').length,
    1,
  )
  assert.deepEqual(ids(await client.drafts.list()), [original.recordKey])
})
