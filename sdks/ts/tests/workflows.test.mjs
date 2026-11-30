import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  createDraft,
  createLabel,
  finalizeDraft,
  prepareSend,
  createSentCopy,
  prepareImport,
  discoverRecipient,
  negotiate,
  ceilings,
  recordCid,
  encodeValue,
  decodeValue,
  planRetention,
  planDeleteMail,
  planStateEdit,
  planCreate,
  planUpdate,
  planDelete,
  isInDefaultView,
  parseAtmail,
  messageReference,
} from '../dist/index.js'
const alice = 'did:example:alice'
const bob = 'did:example:bob'
const carol = 'did:example:carol'
const now = '2026-11-28T18:00:00.000Z'
const mailbox = (did) => `at:space/${did}/network.atmail.mailbox/self`
const store = (did) => ({
  ownerDid: did,
  space: `at:space/${did}/network.atmail.store/self`,
})
const target = (did) => ({
  did,
  mailbox: mailbox(did),
  version: 1,
  limits: { ...ceilings },
})
const declaration = (did) => ({
  $type: 'network.atmail.declaration',
  versions: [2, 1],
  mailbox: mailbox(did),
})

async function sent(to = [bob], bcc = [carol], attachments = []) {
  const draft = await createDraft(
    { to, bcc, subject: 'Hello', text: '**Hi**', attachments },
    { now },
  )
  const message = await finalizeDraft(draft, alice, { now })
  const prepared = await prepareSend(
    message,
    message.recipients.map((r) => target(r.did)),
    { now },
  )
  const publications = prepared.deliveries.map((d, i) => ({
    uri: d.uri,
    cid: d.cid,
    confirmedAt: `2026-11-28T18:00:0${i + 1}.000Z`,
  }))

  return {
    draft,
    message,
    prepared,
    publications,
    pair: await createSentCopy(prepared, publications, now),
  }
}

async function snapshot(pair) {
  return {
    mail: {
      recordKey: pair.recordKey,
      value: pair.mail,
      cid: await recordCid(pair.mail),
    },
    state: {
      recordKey: pair.recordKey,
      value: pair.state,
      cid: await recordCid(pair.state),
    },
  }
}

const source = (delivery) => ({
  uri: delivery.uri,
  cid: delivery.cid,
  value: delivery.value,
})
const noBlob = async () => assert.fail('No blob fetch expected')

test('discovery pins DID, checks mailbox authority, and distinguishes absent from unavailable', async () => {
  const calls = []
  const directory = {
    resolveHandle: async (h) => {
      calls.push(h)

      return bob
    },
    getDeclaration: async (did) => declaration(did),
  }
  assert.deepEqual(
    await discoverRecipient(directory, 'bob.example'),
    target(bob),
  )
  assert.deepEqual(calls, ['bob.example'])
  await discoverRecipient(directory, bob)
  assert.equal(calls.length, 1)
  await assert.rejects(
    discoverRecipient({ ...directory, getDeclaration: async () => null }, bob),
    { code: 'AtmailUnavailable' },
  )
  const unavailable = new Error('network unavailable')
  await assert.rejects(
    discoverRecipient(
      {
        ...directory,
        getDeclaration: async () => {
          throw unavailable
        },
      },
      bob,
    ),
    (e) => e === unavailable,
  )
  await assert.rejects(
    discoverRecipient(
      { ...directory, getDeclaration: async () => declaration(alice) },
      bob,
    ),
    { code: 'MailboxAuthorityMismatch' },
  )
  await assert.rejects(
    discoverRecipient(
      {
        ...directory,
        getDeclaration: async () => ({ ...declaration(bob), versions: [2] }),
      },
      bob,
    ),
    { code: 'UnsupportedVersion' },
  )
})
test('new sends use fresh message IDs; Bcc stays private and visible roles win', async () => {
  const draft = await createDraft(
    { to: [bob, bob], cc: [bob], bcc: [bob, carol] },
    { now },
  )
  assert.deepEqual(draft.value.contents.cc, [])
  const a = await finalizeDraft(draft, alice, { now })
  const b = await finalizeDraft(draft, alice, { now })
  assert.notEqual(a.envelope.contents.messageId, b.envelope.contents.messageId)
  assert.deepEqual(a.recipients, [
    { did: bob, role: 'to' },
    { did: carol, role: 'bcc' },
  ])
  const prepared = await prepareSend(a, [target(bob), target(carol)], { now })

  for (const d of prepared.deliveries) {
    assert(!JSON.stringify(d.value).includes(carol))
    assert(!('recipients' in d.value))
    assert(!('recipient' in d.value))
    assert(!('bcc' in d.value.envelope.contents))
    assert.equal(d.cid, await recordCid(d.value))
  }

  const reference = await messageReference(a.envelope)
  assert.equal(reference.envelopeCid.$link, a.envelopeCid)
  assert.equal(draft.value.contents.messageId, undefined)
})
test('recipient discovery and advertised limits are enforced before publication', async () => {
  const { message } = await sent()
  await assert.rejects(prepareSend(message, [target(bob)]), {
    code: 'RecipientSetMismatch',
  })
  await assert.rejects(prepareSend(message, [target(bob), target(bob)]), {
    code: 'RecipientSetMismatch',
  })
  await assert.rejects(
    prepareSend(message, [
      { ...target(bob), mailbox: mailbox(alice) },
      target(carol),
    ]),
    { code: 'MailboxAuthorityMismatch' },
  )
  await assert.rejects(
    prepareSend(message, [
      { ...target(bob), limits: { maxDeliveryBytes: 1 } },
      target(carol),
    ]),
    { code: 'DeliveryTooLarge' },
  )
  const draft = await createDraft({}, { now })
  await assert.rejects(finalizeDraft(draft, alice), {
    code: 'InvalidRecipientCount',
  })
})
test('sent copy requires every exact publication and records the first confirmation', async () => {
  const { prepared, publications, pair } = await sent()
  await assert.rejects(createSentCopy(prepared, publications.slice(0, 1)), {
    code: 'IncompletePublication',
  })
  await assert.rejects(
    createSentCopy(prepared, [publications[0], publications[0]]),
    { code: 'IncompletePublication' },
  )
  await assert.rejects(
    createSentCopy(prepared, [
      { ...publications[0], cid: publications[1].cid + 'x' },
      publications[1],
    ]),
    { code: 'IncompletePublication' },
  )
  assert.equal(pair.state.placement, 'outbox')
  assert.equal(pair.state.read, true)
  assert.equal(pair.state.sentAt, publications[0].confirmedAt)
  assert.deepEqual(pair.state.labels, [])
  assert.equal(pair.mail.received, undefined)
  assert.equal(pair.mail.recipients[1].role, 'bcc')
  assert.deepEqual(
    await createSentCopy(prepared, [...publications].reverse(), now),
    pair,
  )
  const changed = structuredClone(prepared)
  changed.deliveries[0].value.createdAt = '2026-11-29T00:00:00Z'
  await assert.rejects(createSentCopy(changed, publications), {
    code: 'DeliveryCidMismatch',
  })
})
test('imports authenticate source, verify bytes, and retain exact envelope including unknown fields', async () => {
  const bytes = new TextEncoder().encode('hello')
  const { draft, message } = await sent(
    [bob],
    [],
    [{ name: 'note.txt', mimeType: 'text/plain', bytes }],
  )
  message.envelope.future = { extension: 1 }
  message.envelope.contents.body = {
    $type: 'org.example.richBody',
    future: 'preserve me',
  }
  message.envelopeCid = await recordCid(message.envelope)
  const prepared = await prepareSend(message, [target(bob)], { now })
  const d = prepared.deliveries[0]
  let fetches = 0
  const readBlob = async (blob, options) => {
    fetches++
    assert.equal(options.maxBytes, bytes.length)
    assert.deepEqual(blob, draft.blobs[0].blob)

    return bytes
  }

  const imported = await prepareImport(source(d), {
    ownerDid: bob,
    mailbox: mailbox(bob),
    readBlob,
    receivedAt: now,
  })
  assert.deepEqual(imported.mail.envelope, message.envelope)
  assert.deepEqual(imported.blobs[0].bytes, bytes)
  assert.equal(imported.mail.recipients, undefined)
  assert.equal(imported.state.sentAt, undefined)
  assert.deepEqual(imported.state, {
    $type: 'network.atmail.state',
    read: false,
    placement: 'inbox',
    labels: [],
  })
  assert.equal(fetches, 1)
  await assert.rejects(
    prepareImport(
      {
        ...source(d),
        uri: d.uri.replace('/did:example:alice/', '/did:example:carol/'),
      },
      { ownerDid: bob, mailbox: mailbox(bob), readBlob },
    ),
    { code: 'SenderMismatch' },
  )
  await assert.rejects(
    prepareImport(
      { ...source(d), cid: 'bad' },
      { ownerDid: bob, mailbox: mailbox(bob), readBlob },
    ),
    { code: 'DeliveryCidMismatch' },
  )
  await assert.rejects(
    prepareImport(source(d), {
      ownerDid: alice,
      mailbox: mailbox(alice),
      readBlob,
    }),
    { code: 'MailboxAuthorityMismatch' },
  )
  await assert.rejects(
    prepareImport(source(d), {
      ownerDid: bob,
      mailbox: mailbox(bob),
      readBlob,
      limits: { maxAttachments: 0 },
    }),
    { code: 'TooManyAttachments' },
  )
  assert.equal(fetches, 1, 'reject invalid metadata before fetching bytes')
  await assert.rejects(
    prepareImport(source(d), {
      ownerDid: bob,
      mailbox: mailbox(bob),
      readBlob: async () => new TextEncoder().encode('jello'),
    }),
    { code: 'BlobCidMismatch' },
  )
})
test('Bcc-only incoming mail is valid without listing its recipient in headers', async () => {
  const { prepared } = await sent([], [bob])
  const imported = await prepareImport(source(prepared.deliveries[0]), {
    ownerDid: bob,
    mailbox: mailbox(bob),
    readBlob: noBlob,
    receivedAt: now,
  })
  assert.deepEqual(imported.mail.envelope.contents.to, [])
})
test('self-import before copy save preserves organization and provenance while adding private sent fields', async () => {
  const { prepared, pair: outgoing } = await sent([alice], [])
  const incoming = await prepareImport(source(prepared.deliveries[0]), {
    ownerDid: alice,
    mailbox: mailbox(alice),
    readBlob: noBlob,
    receivedAt: now,
    labels: ['screen'],
  })
  incoming.state.notes = 'keep'
  incoming.state.future = { preserve: true }
  const before = structuredClone(incoming)
  const observed = await snapshot(incoming)
  const { plan } = await planRetention(store(alice), outgoing, {
    kind: 'present',
    pair: observed,
  })
  assert.equal(plan.writes.length, 2)
  const mail = plan.writes.find(
    (w) => w.value.$type === 'network.atmail.mail',
  ).value
  const state = plan.writes.find(
    (w) => w.value.$type === 'network.atmail.state',
  ).value
  assert.deepEqual(mail.received, incoming.mail.received)
  assert.equal(mail.storedAt, incoming.mail.storedAt)
  assert.deepEqual(mail.recipients, outgoing.mail.recipients)
  assert.deepEqual(state, { ...incoming.state, sentAt: outgoing.state.sentAt })
  assert.equal(state.placement, 'inbox')
  assert.deepEqual(incoming, before)
  assert.deepEqual(
    plan.checks.map((c) => c.expected),
    [observed.mail.cid, observed.state.cid],
  )
  const saved = { recordKey: incoming.recordKey, mail, state }
  const retry = await planRetention(store(alice), outgoing, {
    kind: 'present',
    pair: await snapshot(saved),
  })
  assert.deepEqual(retry.plan.writes, [])
})
test('self-import after copy save keeps outbox and guards both records even if only mail changes', async () => {
  const { prepared, pair } = await sent([alice], [])
  pair.state.labels = ['archive']
  const incoming = await prepareImport(source(prepared.deliveries[0]), {
    ownerDid: alice,
    mailbox: mailbox(alice),
    readBlob: noBlob,
    receivedAt: now,
  })
  const observed = await snapshot(pair)
  const { plan } = await planRetention(store(alice), incoming, {
    kind: 'present',
    pair: observed,
  })
  assert.equal(plan.writes.length, 1)
  assert.equal(plan.writes[0].value.$type, 'network.atmail.mail')
  assert.deepEqual(
    plan.checks.map((c) => c.expected),
    [observed.mail.cid, observed.state.cid],
  )
  assert.equal(pair.state.placement, 'outbox')
  const merged = { ...pair, mail: plan.writes[0].value }
  incoming.mail.received.receivedAt = '2026-11-30T00:00:00Z'
  const duplicate = await planRetention(store(alice), incoming, {
    kind: 'present',
    pair: await snapshot(merged),
  })
  assert.deepEqual(duplicate.plan.writes, [])
})
test('retention requires atomic suppression, create-only writes and independent blobs', async () => {
  const { pair } = await sent(
    [bob],
    [],
    [{ name: 'a', mimeType: 'text/plain', bytes: new Uint8Array([1]) }],
  )
  const { plan } = await planRetention(store(alice), pair, {
    kind: 'absent',
    copySave: 'never-attempted',
  })
  assert(plan.checks.every((c) => c.expected === null))
  assert(plan.writes.every((w) => w.action === 'create'))
  assert.equal(plan.requiredBlobs.length, 1)
  assert.deepEqual(plan.suppression, {
    identity: {
      sender: alice,
      messageId: pair.mail.envelope.contents.messageId,
      recipient: alice,
    },
    require: 'not-deleted',
    remember: 'retained',
  })
  await assert.rejects(
    planRetention(store(alice), pair, {
      kind: 'absent',
      copySave: 'uncertain',
    }),
    { code: 'UncertainCopySave' },
  )
  assert.deepEqual(
    await planRetention(store(alice), pair, { kind: 'deleted' }),
    { status: 'suppressed' },
  )
  await assert.rejects(
    planRetention(store(bob), pair, {
      kind: 'absent',
      copySave: 'never-attempted',
    }),
    { code: 'PrivateRecipientsOwnerMismatch' },
  )
})
test('conflicting envelope or sent metadata never overwrites a retained pair', async () => {
  const { pair } = await sent()
  const observed = await snapshot(pair)
  const changed = structuredClone(pair)
  changed.mail.envelope.contents.subject = 'tamper'
  changed.mail.envelopeCid.$link = await recordCid(changed.mail.envelope)
  await assert.rejects(
    planRetention(store(alice), changed, { kind: 'present', pair: observed }),
    { code: 'EnvelopeConflict' },
  )
  const changedTime = structuredClone(pair)
  changedTime.state.sentAt = now
  await assert.rejects(
    planRetention(store(alice), changedTime, {
      kind: 'present',
      pair: observed,
    }),
    { code: 'SentAtConflict' },
  )
  const changedRecipients = structuredClone(pair)
  changedRecipients.mail.recipients.pop()
  await assert.rejects(
    planRetention(store(alice), changedRecipients, {
      kind: 'present',
      pair: observed,
    }),
    { code: 'RecipientsConflict' },
  )
})
test('scheduled deletion checks trash and both CIDs and preserves suppression', async () => {
  const { pair } = await sent()
  await assert.rejects(
    planDeleteMail(store(alice), await snapshot(pair), { scheduled: true }),
    { code: 'NotTrashed' },
  )
  pair.state.labels = ['trash']
  const observed = await snapshot(pair)
  const plan = await planDeleteMail(store(alice), observed, { scheduled: true })
  assert.equal(plan.writes.length, 2)
  assert(plan.writes.every((w) => w.action === 'delete'))
  assert.deepEqual(
    plan.checks.map((c) => c.expected),
    [observed.mail.cid, observed.state.cid],
  )
  assert.equal(plan.suppression.remember, 'deleted')
  const restored = structuredClone(pair.state)
  restored.labels = []
  assert.notEqual(
    await recordCid(restored),
    plan.checks[1].expected,
    'restoring must invalidate the scheduled deletion',
  )
})
test('state edits preserve unknown fields and sentAt, use observed CID and reject invalid labels', async () => {
  const { pair } = await sent()
  pair.state.future = { x: 1 }
  const observed = (await snapshot(pair)).state
  const plan = await planStateEdit(store(alice), observed, {
    read: false,
    labels: ['archive', 'trash'],
    notes: 'hello',
  })
  assert.equal(plan.checks[0].expected, observed.cid)
  assert.equal(plan.writes[0].value.sentAt, pair.state.sentAt)
  assert.deepEqual(plan.writes[0].value.future, { x: 1 })
  assert(!isInDefaultView(plan.writes[0].value, 'outbox'))
  assert(isInDefaultView(pair.state, 'outbox'))
  await assert.rejects(
    planStateEdit(store(alice), observed, { labels: ['screen'] }),
    { code: 'InvalidScreenPlacement' },
  )
  await assert.rejects(
    planStateEdit(store(alice), { ...observed, cid: 'wrong' }, { read: false }),
    { code: 'SnapshotCidMismatch' },
  )
  await assert.rejects(
    planUpdate(store(alice), observed, { ...observed.value, sentAt: now }),
    { code: 'SentAtConflict' },
  )
  assert.deepEqual(
    (await planStateEdit(store(alice), observed, { read: true })).writes,
    [],
  )
})
test('draft and UUID label CRUD use ordinary record-CID CAS without lifecycle fields', async () => {
  const label = await createLabel('Work', '#123abc')
  const renamed = { ...label.value, name: 'Team' }
  const old = { ...label, cid: await recordCid(label.value) }
  assert.equal(
    (await planCreate(store(alice), label.recordKey, label.value)).checks[0]
      .expected,
    null,
  )
  assert.equal(
    (await planUpdate(store(alice), old, renamed)).checks[0].expected,
    old.cid,
  )
  assert.equal((await planDelete(store(alice), old)).writes[0].action, 'delete')
  assert.match(label.recordKey, /^[a-f0-9-]{36}$/)
  const draft = await createDraft({}, { now })
  assert.equal(draft.value.state, undefined)
  assert.equal(draft.value.revision, undefined)
  assert.equal(
    (
      await planDelete(store(alice), {
        ...draft,
        cid: await recordCid(draft.value),
      })
    ).suppression,
    undefined,
  )
  assert.notEqual((await createLabel('Work')).recordKey, label.recordKey)
  const parsed = await parseAtmail('network.atmail.label', label.value, {
    recordKey: label.recordKey,
  })
  parsed.name = 'changed'
  assert.equal(label.value.name, 'Work')
  assert.deepEqual(decodeValue(encodeValue(label.value)), label.value)
})

test('direct negotiation validates untrusted declarations', async () => {
  assert.deepEqual(await negotiate(bob, declaration(bob)), target(bob))
  await assert.rejects(negotiate(bob, declaration(alice)), {
    code: 'MailboxAuthorityMismatch',
  })
  await assert.rejects(
    negotiate(bob, { ...declaration(bob), versions: [1, 1] }),
    { code: 'DuplicateVersion' },
  )
  await assert.rejects(
    negotiate(bob, { ...declaration(bob), limits: { maxAttachments: -1 } }),
  )
})
test('generic CRUD cannot bypass paired mail retention or deletion from JavaScript', async () => {
  const { pair } = await sent()
  const observed = await snapshot(pair)
  await assert.rejects(planCreate(store(alice), pair.recordKey, pair.mail), {
    code: 'UnsupportedOperation',
  })
  await assert.rejects(planUpdate(store(alice), observed.mail, pair.mail), {
    code: 'UnsupportedOperation',
  })
  await assert.rejects(planDelete(store(alice), observed.mail), {
    code: 'UnsupportedOperation',
  })
  await assert.rejects(planDelete(store(alice), observed.state), {
    code: 'UnsupportedOperation',
  })
  await assert.rejects(planRetention(store(alice), pair, { kind: 'absent' }), {
    code: 'UncertainCopySave',
  })
})
test('first confirmation preserves sub-millisecond precision and is independent of list order', async () => {
  const { prepared, publications } = await sent()
  publications[0].confirmedAt = '2026-11-28T18:00:01.000002Z'
  publications[1].confirmedAt = '2026-11-28T18:00:01.000001Z'
  assert.equal(
    (await createSentCopy(prepared, publications, now)).state.sentAt,
    publications[1].confirmedAt,
  )
  assert.deepEqual(
    await createSentCopy(prepared, publications, now),
    await createSentCopy(prepared, [...publications].reverse(), now),
  )
})
