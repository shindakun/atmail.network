import { AtmailClientCore as AtmailClient } from '../dist/internal/client.js'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { MailItem, WriteConflictError, recordCid } from '../dist/index.js'
import { SyncAdapter, mailbox, store } from './support/mailbox-source.mjs'
import { MemoryAdapter } from './support/memory-adapter.mjs'

const alice = 'did:example:alice'
const bob = 'did:example:bob'
const work = '00000000-0000-4000-8000-000000000001'
const project = '00000000-0000-4000-8000-000000000002'
const clientFor = (adapter, did = bob) =>
  new AtmailClient({
    adapter,
    did,
    mailbox: mailbox(did),
    store: store(did),
  })
const keys = (page) => page.items.map((item) => item.recordKey)

async function setup(count = 3) {
  const adapter = new SyncAdapter(bob)
  const sender = clientFor(adapter, alice)
  const client = clientFor(adapter)
  const sent = []

  for (let i = 0; i < count; i++) {
    sent.push(await sender.send({ to: [bob], text: `Message ${i}` }))
  }

  await client.syncMailbox()

  return { adapter, sender, client, sent }
}

// Set explicit local timestamps in the model, avoiding timing-dependent order.
async function setDates(adapter, did, key, { storedAt, receivedAt, sentAt }) {
  const mail = adapter.records.get(`${store(did)}/network.atmail.mail/${key}`)
  const state = adapter.records.get(`${store(did)}/network.atmail.state/${key}`)

  if (storedAt) {
    mail.value.storedAt = storedAt
  }

  if (receivedAt) {
    mail.value.received.receivedAt = receivedAt
  }

  if (sentAt) {
    state.value.sentAt = sentAt
  }

  mail.cid = await recordCid(mail.value)
  state.cid = await recordCid(state.value)
}

test('sync then list returns actionable retained mail and listing alone works after restart', async () => {
  const { adapter, client, sender, sent } = await setup()
  const reads = adapter.mailboxSync.calls.length
  const page = await client.listMail()
  assert.equal(page.items.length, 3)
  assert.equal(page.cursor, undefined)
  assert(page.items.every((mail) => mail instanceof MailItem))
  assert.deepEqual(
    new Set(keys(page)),
    new Set(sent.map((mail) => mail.recordKey)),
  )
  assert.deepEqual(keys(await clientFor(adapter).listMail()), keys(page))
  assert.equal(adapter.mailboxSync.calls.length, reads)
  assert.equal((await sender.listMail()).items.length, 0)
  assert.equal((await sender.listMail({ view: 'outbox' })).items.length, 3)

  await page.items[0].markRead()
  assert.equal((await client.getMail(page.items[0].recordKey)).state.read, true)
  const query = adapter.events.find((event) => event[0] === 'listMail')[2]
  assert.equal(query.limit, 50)
  assert.equal(query.view, 'inbox')
})

test('default views hide fixed labels; all and label intersections include retained hidden mail', async () => {
  const { client, sender, sent } = await setup(5)
  const incoming = await Promise.all(
    sent.map((item) => client.getMail(item.recordKey)),
  )
  const outgoing = await Promise.all(
    sent.map((item) => sender.getMail(item.recordKey)),
  )
  await incoming[1].archive()
  await incoming[2].trash()
  await incoming[3].screen()
  await incoming[0].addLabel(work)
  await incoming[1].addLabel(work)
  await incoming[1].addLabel(project)
  await outgoing[1].archive()
  await outgoing[2].trash()
  await incoming[4].delete()

  assert.deepEqual(keys(await client.listMail()), [incoming[0].recordKey])
  assert.equal((await client.listMail({ view: 'all' })).items.length, 4)
  assert.equal((await sender.listMail({ view: 'outbox' })).items.length, 3)
  assert.deepEqual(
    keys(await client.listMail({ view: 'all', labels: ['trash'] })),
    [incoming[2].recordKey],
  )
  assert.deepEqual(
    keys(await client.listMail({ view: 'all', labels: ['screen'] })),
    [incoming[3].recordKey],
  )
  assert.deepEqual(keys(await client.listMail({ labels: [work] })), [
    incoming[0].recordKey,
  ])
  assert.deepEqual(
    keys(await client.listMail({ view: 'all', labels: [work, project, work] })),
    [incoming[1].recordKey],
  )
  assert.equal((await client.listMail({ labels: ['archive'] })).items.length, 0)
})

test('views order by receipt, publication, or retention time with full fractional precision', async () => {
  const { adapter, client, sender, sent } = await setup()
  const ids = sent.map((item) => item.recordKey)

  for (const [index, key] of ids.entries()) {
    await setDates(adapter, bob, key, {
      receivedAt: [
        '2026-11-28T18:00:00.0002Z',
        '2026-11-28T10:00:00.0001-08:00',
        '2026-11-28T18:00:00.0003Z',
      ][index],
      storedAt: `2026-11-28T18:00:0${index}Z`,
    })
    await setDates(adapter, alice, key, {
      sentAt: `2026-11-28T18:00:0${2 - index}Z`,
    })
  }

  assert.deepEqual(keys(await client.listMail()), [ids[2], ids[0], ids[1]])
  assert.deepEqual(
    keys(await client.listMail({ view: 'all' })),
    [...ids].reverse(),
  )
  assert.deepEqual(keys(await sender.listMail({ view: 'outbox' })), ids)
})

test('equal instants use descending record keys across pages, regardless of datetime representation', async () => {
  const { adapter, client, sent } = await setup()
  const times = [
    '2026-11-28T18:00:00.1Z',
    '2026-11-28T10:00:00.100-08:00',
    '2026-11-28T18:00:00.1000Z',
  ]

  for (const [index, item] of sent.entries()) {
    await setDates(adapter, bob, item.recordKey, { receivedAt: times[index] })
  }

  const all = []
  let cursor

  do {
    const page = await client.listMail({ limit: 1, cursor })
    all.push(...keys(page))
    cursor = page.cursor
  } while (cursor)

  assert.deepEqual(
    all,
    sent
      .map((item) => item.recordKey)
      .sort()
      .reverse(),
  )
})

test('live keyset pagination survives new arrivals and boundary deletion and binds cursors to the query', async () => {
  const { adapter, client, sender, sent } = await setup(5)

  for (const [index, item] of sent.entries()) {
    await setDates(adapter, bob, item.recordKey, {
      receivedAt: `2026-11-28T18:00:0${index}Z`,
    })
  }

  const first = await client.listMail({ limit: 2 })
  assert.deepEqual(keys(first), [sent[4].recordKey, sent[3].recordKey])
  await first.items[1].delete()
  const fresh = await sender.send({ to: [bob] })
  await client.syncMailbox()
  await setDates(adapter, bob, fresh.recordKey, {
    receivedAt: '2026-11-29T18:00:00Z',
  })

  const next = await client.listMail({ limit: 1, cursor: first.cursor })
  assert.deepEqual(keys(next), [sent[2].recordKey])
  const last = await client.listMail({ limit: 2, cursor: next.cursor })
  assert.deepEqual(keys(last), [sent[1].recordKey, sent[0].recordKey])
  assert.equal(last.cursor, undefined)
  assert.equal(keys(await client.listMail())[0], fresh.recordKey)

  for (const options of [{ view: 'all' }, { labels: [work] }]) {
    await assert.rejects(
      client.listMail({ ...options, cursor: first.cursor }),
      { code: 'InvalidMailCursor' },
    )
  }

  await assert.rejects(sender.listMail({ cursor: first.cursor }), {
    code: 'InvalidMailCursor',
  })
})

test('listed objects retain CAS semantics and a fresh list reflects organization changes', async () => {
  const { client } = await setup(1)
  const first = (await client.listMail()).items[0]
  const stale = (await client.listMail()).items[0]
  await first.markRead()
  await assert.rejects(stale.archive(), WriteConflictError)
  await first.archive()
  assert.deepEqual(await client.listMail(), { items: [] })
  const archived = (await client.listMail({ view: 'all', labels: ['archive'] }))
    .items[0]
  assert.equal(archived.state.read, true)
  await archived.delete()
  assert.deepEqual(await client.listMail({ view: 'all' }), { items: [] })
})

test('invalid list options fail before adapter IO', async () => {
  const adapter = new MemoryAdapter()
  const client = clientFor(adapter)

  for (const [options, code] of [
    [{ view: 'archive' }, 'InvalidMailView'],
    ...[0, -1, 101, 1.5, NaN, Infinity, '50'].map((limit) => [
      { limit },
      'InvalidMailLimit',
    ]),
    ...[['work'], 'archive', [42], Array(101).fill(work)].map((labels) => [
      { labels },
      'InvalidMailLabels',
    ]),
    ...['', 1].map((cursor) => [{ cursor }, 'InvalidMailCursor']),
  ]) {
    await assert.rejects(client.listMail(options), { code })
  }

  assert.equal(adapter.events.length, 0)
})

test('listing validates returned pairs, filters, order, and pagination instead of hiding adapter errors', async () => {
  const { adapter, client, sent } = await setup()
  const original = adapter.listMail.bind(adapter)
  const query = { view: 'inbox', labels: [], limit: 50 }
  const base = await original({ ownerDid: bob, space: store(bob) }, query)

  for (const [change, code] of [
    [
      (page) => {
        page.items[0].state.cid = 'wrong'
      },
      'SnapshotCidMismatch',
    ],
    [
      (page) => {
        page.items[0].state.recordKey =
          sent[1].recordKey === page.items[0].mail.recordKey
            ? sent[0].recordKey
            : sent[1].recordKey
      },
      'MailKeyMismatch',
    ],
    [
      (page) => {
        page.items[1] = page.items[0]
      },
      'DuplicateMail',
    ],
    [
      (page) => {
        page.items.reverse()
      },
      'InvalidMailOrder',
    ],
    [
      (page) => {
        page.cursor = ''
      },
      'InvalidMailCursor',
    ],
    [
      (page) => {
        page.cursor = 'same'
      },
      'InvalidMailCursor',
    ],
    [
      (page) => {
        page.items = []
        page.cursor = 'next'
      },
      'InvalidMailCursor',
    ],
    [
      (page) => {
        page.items.push(...page.items)
      },
      'InvalidMailPage',
    ],
  ]) {
    adapter.listMail = async () => {
      const page = structuredClone(base)
      change(page)

      return page
    }

    await assert.rejects(client.listMail({ cursor: 'same', limit: 3 }), {
      code,
    })
  }

  adapter.listMail = async () => base
  await assert.rejects(client.listMail({ labels: [work] }), {
    code: 'MailQueryMismatch',
  })
  const foreign = await original(
    { ownerDid: alice, space: store(alice) },
    { ...query, view: 'outbox' },
  )
  adapter.listMail = async () => foreign
  await assert.rejects(client.listMail({ view: 'all' }), {
    code: 'PrivateRecipientsOwnerMismatch',
  })
})

test(
  'listing supports cancellation, including adapters that ignore the signal',
  { timeout: 2000 },
  async () => {
    const adapter = new MemoryAdapter()
    const client = clientFor(adapter)
    const stopped = new AbortController()
    stopped.abort()
    await assert.rejects(client.listMail({ signal: stopped.signal }), {
      name: 'AbortError',
    })
    assert.equal(adapter.events.length, 0)
    let started
    const requested = new Promise((resolve) => {
      started = resolve
    })
    const controller = new AbortController()
    adapter.listMail = async (_store, query) => {
      assert.equal(query.signal, controller.signal)
      started()

      return new Promise(() => {})
    }

    const pending = client.listMail({ signal: controller.signal })
    await requested
    controller.abort()
    await assert.rejects(pending, { name: 'AbortError' })
  },
)

test('unsupported adapters and read failures are explicit; an empty store returns an empty page', async () => {
  const adapter = new MemoryAdapter()
  const client = clientFor(adapter)
  assert.deepEqual(await client.listMail(), { items: [] })
  adapter.listMail = undefined
  await assert.rejects(client.listMail(), { code: 'MailListingUnavailable' })
  const error = new Error('Store unavailable')
  adapter.listMail = async () => {
    throw error
  }

  await assert.rejects(client.listMail(), (caught) => caught === error)
})
