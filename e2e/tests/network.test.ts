import assert from 'node:assert/strict'
import { test, beforeEach, afterEach } from 'node:test'
import { readFile, writeFile } from 'node:fs/promises'
import { P256Keypair } from '@atproto/crypto'
import {
  validateBlob,
  inspectDelivery,
  recordCid,
  createDraft,
  finalizeDraft,
  prepareSend,
  ceilings,
  type Envelope,
} from '@atmail/sdk'
import {
  createActor,
  control,
  prepare,
  publish,
  retainOnce,
  rpc,
  RpcError,
  toJson,
} from '../src/client.ts'
import type { Fault } from '../src/faults.ts'
import {
  artifacts,
  fixture,
  eventually,
  restart,
  type Trace,
} from './support.ts'
// Keep one test entrypoint: all cases share the run's temporary identity allocator.
import './cases/sdk.ts'
import './cases/publication.ts'
import './cases/retention.ts'
import './cases/isolation.ts'
import './cases/expiry.ts'
import './cases/races.ts'
import './cases/crashes.ts'
import './cases/lifecycle.ts'
import './cases/discovery.ts'
import './cases/bounds.ts'
import './cases/goread.ts'
import './cases/gomail.ts'
import './cases/gooauth.ts'
import './cases/atmaild-oauth.ts'
import './cases/notifications.ts'

beforeEach(async () => {
  await control('reset', {})
})
afterEach(async () => {
  await control('faults', [])
})

for (const [name, from, to] of [
  ['colocated', 'pds-a', 'pds-a'],
  ['split hosts', 'pds-a', 'pds-b'],
] as const) {
  test('delivery topology: ' + name, { timeout: 60_000 }, async () => {
    const f = await fixture(from, to)
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    const declaration = await rpc<{ value: { mailbox: string } }>(
      f.recipient.endpoint,
      'com.atproto.repo.getRecord',
      {
        repo: f.recipient.did,
        collection: 'network.atmail.declaration',
        rkey: 'self',
      },
    )
    assert.equal(declaration.value.mailbox, f.mailbox)
    await publish(f.sender, delivery)
    await eventually(
      () => f.credential.writers(),
      (writers) => writers.some((writer) => writer.repo === f.sender.did),
    )
    const snapshot = await f.credential.snapshot(f.sender.did)
    assert.equal(snapshot.records.length, 1)
    assert.deepEqual(toJson(snapshot.records[0]), delivery.value)
    const record = await f.credential.record(f.sender.did, delivery.recordKey)
    const candidate = await inspectDelivery(record, {
      ownerDid: f.recipient.did,
      mailbox: f.mailbox,
    })
    assert.equal(
      candidate.mail.envelopeCid.$link,
      delivery.value.envelopeCid.$link,
    )
    assert.equal(candidate.state.placement, 'inbox')
  })
}

test(
  'three-host fan-in discovers every writer through paginated authenticated reads',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const third = await createActor('pds-c', 'sender-c')
    const records = await Promise.all(
      [f.sender, third].map(async (sender) => {
        const { delivery } = await prepare(sender, f.recipient, f.mailbox)
        await publish(sender, delivery)
        return { sender, delivery }
      }),
    )
    const writers = await eventually(
      () => f.credential.writers(),
      (writers) =>
        records.every(({ sender }) =>
          writers.some((writer) => writer.repo === sender.did),
        ),
    )
    assert.equal(
      new Set(writers.map((writer) => writer.repo)).size,
      writers.length,
    )
    for (const { sender, delivery } of records) {
      assert.equal(
        (await f.credential.record(sender.did, delivery.recordKey)).cid,
        delivery.cid,
      )
    }
  },
)

test(
  'independent devices receive the same envelope; unrelated accounts and wrong credential keys cannot read it',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const second = await f.recipient.device('client-b')
    const secondCredential = await second.authorize(f.mailbox)
    assert.notEqual(secondCredential.key.did(), f.credential.key.did())
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    assert.equal(
      (await secondCredential.record(f.sender.did, delivery.recordKey)).cid,
      delivery.cid,
    )
    assert.equal(
      (await f.credential.record(f.sender.did, delivery.recordKey)).cid,
      delivery.cid,
    )
    const outsider = await createActor('pds-c', 'outsider')
    await assert.rejects(
      outsider.authorize(f.mailbox),
      (error: unknown) =>
        error instanceof RpcError &&
        ['AccountNotAuthorized', 'NotAuthorized', 'SpaceNotFound'].includes(
          error.error,
        ),
    )
    secondCredential.key = await P256Keypair.create()
    await assert.rejects(
      secondCredential.record(f.sender.did, delivery.recordKey),
      (error: unknown) =>
        error instanceof RpcError &&
        /Signature|Credential|Token/.test(error.error),
    )
  },
)

test(
  'three-host fan-out keeps Bcc private and credentials bound to each recipient mailbox',
  { timeout: 60_000 },
  async () => {
    const sender = await createActor('pds-a', 'sender')
    const visible = await createActor('pds-b', 'client-a')
    const blind = await createActor('pds-c', 'client-b')
    const visibleMailbox = await visible.createSpace('mailbox')
    const blindMailbox = await blind.createSpace('mailbox')
    const draft = await createDraft({
      to: [visible.did],
      bcc: [blind.did],
      text: 'Private fan-out',
    })
    const message = await finalizeDraft(draft, sender.did)
    const prepared = await prepareSend(message, [
      {
        did: visible.did,
        mailbox: visibleMailbox,
        version: 1,
        limits: { ...ceilings },
      },
      {
        did: blind.did,
        mailbox: blindMailbox,
        version: 1,
        limits: { ...ceilings },
      },
    ])
    for (const delivery of prepared.deliveries) {
      assert(!JSON.stringify(delivery.value).includes(blind.did))
      await publish(sender, delivery)
    }
    const left = await visible.authorize(visibleMailbox)
    const right = await blind.authorize(blindMailbox)
    assert.equal((await left.snapshot(sender.did)).records.length, 1)
    assert.equal((await right.snapshot(sender.did)).records.length, 1)
    left.space = blindMailbox
    await assert.rejects(left.snapshot(sender.did), RpcError)
  },
)

test(
  'a lost write response reconciles the exact published identity without another publication',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await control('faults', [
      {
        id: 'lost-write-response',
        target: 'pds-a.test',
        path: '/xrpc/com.atproto.space.createRecord',
        action: 'drop-response',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(publish(f.sender, delivery))
    const stored = await f.sender.call<{ cid: string; value: unknown }>(
      'com.atproto.space.getRecord',
      {
        space: f.mailbox,
        repo: f.sender.did,
        collection: 'network.atmail.delivery',
        rkey: delivery.recordKey,
      },
    )
    assert.equal(stored.cid, delivery.cid)
    assert.equal(await recordCid(stored.value), delivery.cid)
    assert.equal((await f.credential.snapshot(f.sender.did)).records.length, 1)
    const traces = await control<Trace[]>('traces')
    const writes = traces.filter(
      (trace) => trace.path === '/xrpc/com.atproto.space.createRecord',
    )
    assert.equal(writes.length, 1)
    assert.equal(writes[0].forwarded, true)
    assert.equal(writes[0].status, 200)
  },
)

test(
  'polling recovers a delivery when its client notification is discarded',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const credential = await f.recipient.authorize(f.mailbox, 'client-a.test')
    await control('faults', [
      {
        id: 'lost-client-notice',
        target: 'client-a.test',
        path: '/xrpc/com.atproto.space.notifySpaceUpdate',
        action: 'discard',
      },
    ] satisfies Fault[])
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    await eventually(
      () => control<Trace[]>('traces'),
      (traces) => traces.some((trace) => trace.fault === 'lost-client-notice'),
    )
    await eventually(
      () => credential.writers(),
      (writers) => writers.some((writer) => writer.repo === f.sender.did),
    )
    assert.equal(
      (await credential.record(f.sender.did, delivery.recordKey)).cid,
      delivery.cid,
    )
    const notices =
      await control<{ body: { token: string } }[]>('notifications')
    assert(
      !notices.some(
        (notice) => notice.body.token === credential.notificationToken,
      ),
    )
  },
)

test(
  'delayed and duplicate writer notifications do not roll back the advertised revision',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const first = await prepare(f.sender, f.recipient, f.mailbox, 'first')
    const second = await prepare(f.sender, f.recipient, f.mailbox, 'second')
    await control('faults', [
      {
        id: 'reorder',
        target: 'pds-b.test',
        path: '/xrpc/com.atproto.space.notifyRepoUpdate',
        action: 'delay',
        delayMs: 3000,
        remaining: 1,
      },
    ] satisfies Fault[])
    const writing = publish(f.sender, first.delivery)
    await eventually(
      () => control<Fault[]>('faults'),
      (rules) => rules[0].remaining === 0,
    )
    await control('faults', [
      {
        id: 'duplicate',
        target: 'pds-b.test',
        path: '/xrpc/com.atproto.space.notifyRepoUpdate',
        action: 'duplicate',
        remaining: 1,
      },
    ] satisfies Fault[])
    await publish(f.sender, second.delivery)
    await writing
    // Both notices must arrive before checking the final revision. Otherwise a
    // late stale notice could roll it back after the assertion has passed.
    const traces = await eventually(
      () => control<Trace[]>('traces'),
      (traces) =>
        ['reorder', 'duplicate'].every((id) =>
          traces.some((trace) => trace.fault === id),
        ),
    )
    const reordered = traces.findIndex((trace) => trace.fault === 'reorder')
    const duplicate = traces.findIndex((trace) => trace.fault === 'duplicate')
    assert(duplicate < reordered, 'The newer notification must arrive first')
    assert.equal(traces[reordered].status, 200)
    assert.equal(traces[duplicate].status, 200)
    assert.equal(traces[duplicate].duplicateStatus, 200)
    const snapshot = await f.credential.snapshot(f.sender.did)
    const writers = await eventually(
      () => f.credential.writers(),
      (writers) =>
        writers.find((writer) => writer.repo === f.sender.did)?.repoRev ===
        snapshot.commit.rev,
    )
    assert.equal(
      writers.find((writer) => writer.repo === f.sender.did)?.repoRev,
      snapshot.commit.rev,
    )
    assert.equal(snapshot.records.length, 2)
  },
)

test(
  'a writer-to-authority partition survives sender restart and retries notification without republishing',
  { timeout: 150_000 },
  async () => {
    const f = await fixture()
    await control('faults', [
      {
        id: 'partition-authority',
        source: 'pds-a',
        target: 'pds-b.test',
        path: '/xrpc/com.atproto.space.notifyRepoUpdate',
        action: 'status',
        status: 503,
      },
    ] satisfies Fault[])
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    await eventually(
      () => control<Trace[]>('traces'),
      (traces) => traces.some((trace) => trace.fault === 'partition-authority'),
    )
    assert(
      !(await f.credential.writers()).some(
        (writer) => writer.repo === f.sender.did,
      ),
    )
    await control('faults', [])
    await restart('pds-a')
    await eventually(
      () => f.credential.writers(),
      (writers) => writers.some((writer) => writer.repo === f.sender.did),
      90_000,
    )
    assert.equal(
      (await f.credential.record(f.sender.did, delivery.recordKey)).cid,
      delivery.cid,
    )
    const traces = await control<Trace[]>('traces')
    assert.equal(
      traces.filter(
        (trace) => trace.path === '/xrpc/com.atproto.space.createRecord',
      ).length,
      1,
    )
  },
)

test(
  'a partition affecting one client leaves another client able to sync and heals without data loss',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const second = await (
      await f.recipient.device('client-b')
    ).authorize(f.mailbox)
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    await control('faults', [
      {
        id: 'client-partition',
        source: 'client-b',
        target: 'pds-a.test',
        path: '/xrpc/com.atproto.space.getRepo',
        action: 'status',
        status: 503,
      },
    ] satisfies Fault[])
    await assert.rejects(
      second.snapshot(f.sender.did),
      (error: unknown) => error instanceof RpcError && error.status === 503,
    )
    assert.equal((await f.credential.snapshot(f.sender.did)).records.length, 1)
    await control('faults', [])
    assert.equal(
      (await second.snapshot(f.sender.did)).records[0].cid.toString(),
      delivery.cid,
    )
  },
)

test(
  'corrupted repository bytes are rejected before importing any mail',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    await control('faults', [
      {
        id: 'corrupt-star',
        target: 'pds-a.test',
        path: '/xrpc/com.atproto.space.getRepo',
        action: 'corrupt',
        remaining: 1,
      },
    ] satisfies Fault[])
    await assert.rejects(
      f.credential.snapshot(f.sender.did),
      (error: unknown) =>
        error instanceof Error && !(error instanceof RpcError),
    )
    const traces = await control<Trace[]>('traces')
    const corrupted = traces.find((trace) => trace.fault === 'corrupt-star')
    assert.equal(corrupted?.status, 200)
    assert.equal(corrupted?.forwarded, true)
    assert.equal(
      (await f.credential.snapshot(f.sender.did)).records[0].cid.toString(),
      delivery.cid,
    )
  },
)

test(
  'incremental pagination verifies the digest; cleared history requires a verified full snapshot',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const initial = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, initial.delivery)
    const baseline = await f.credential.snapshot(f.sender.did)
    for (let i = 0; i < 3; i++) {
      const next = await prepare(f.sender, f.recipient, f.mailbox, 'page ' + i)
      await publish(f.sender, next.delivery)
    }
    const delta = await f.credential.delta(f.sender.did, baseline)
    assert.equal(delta.operations.length, 3)
    const fresh = await f.credential.snapshot(f.sender.did)
    assert.equal(delta.commit.rev, fresh.commit.rev)
    await f.sender.call(
      'com.atproto.space.clearRecords',
      { space: f.mailbox, repo: f.sender.did },
      'POST',
    )
    await assert.rejects(
      f.credential.delta(f.sender.did, fresh),
      /digest mismatch/,
    )
    assert.equal((await f.credential.snapshot(f.sender.did)).records.length, 0)
  },
)

test(
  'first retention copies blobs into the recipient store and survives source deletion',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const prepared = await prepare(
      f.sender,
      f.recipient,
      f.mailbox,
      'attachment',
      true,
    )
    const { delivery, blobs } = prepared
    await publish(f.sender, delivery, blobs)
    const pair = await retainOnce(
      f.recipient,
      f.credential,
      f.sender,
      delivery,
      f.store,
    )
    await f.sender.call(
      'com.atproto.space.deleteRecord',
      {
        space: f.mailbox,
        repo: f.sender.did,
        collection: 'network.atmail.delivery',
        rkey: delivery.recordKey,
      },
      'POST',
    )
    await assert.rejects(
      f.credential.record(f.sender.did, delivery.recordKey),
      (error: unknown) =>
        error instanceof RpcError && error.error === 'RecordNotFound',
    )
    const privateCredential = await f.recipient.authorize(f.store)
    const copy = await privateCredential.record(
      f.recipient.did,
      pair.recordKey,
      'network.atmail.mail',
    )
    assert.equal(copy.cid, await recordCid(pair.mail))
    const state = await privateCredential.record(
      f.recipient.did,
      pair.recordKey,
      'network.atmail.state',
    )
    assert.equal(state.cid, await recordCid(pair.state))
    assert.deepEqual(state.value, pair.state)
    const blob = (pair.mail.envelope as Envelope).attachments[0]
    const { response } = await privateCredential.request(
      'com.atproto.space.getBlob',
      f.recipient.did,
      { cid: blob.ref.$link },
    )
    await validateBlob(blob, new Uint8Array(await response.arrayBuffer()))
    await assert.rejects(f.sender.authorize(f.store), RpcError)
  },
)

test('capability report separates upstream CAS blockers from adapter implementation and coverage', async (t) => {
  const schema = JSON.parse(
    await readFile('/app/lexicons/com/atproto/space/applyWrites.json', 'utf8'),
  )
  assert(
    !('swapRecord' in schema.defs.update.properties),
    'Upstream now advertises CAS: implement and exercise conditional adapter writes',
  )
  const report = {
    upstream: {
      recordCidCas: false,
      atomicCreateOnlyBatches: true,
      blockers: [
        'Atomic record-CID conditions in applyWrites (including all-or-nothing stale-batch rejection)',
      ],
      updateFields: Object.keys(schema.defs.update.properties),
    },
    adapter: {
      implemented: true,
      package: '@atmail/sdk',
      publicConstructor: 'AtmailClient({ session, mailbox, store })',
      builtInIdentityResolution: true,
      publicAdapterInjection: false,
      authenticatedReads: true,
      publicationRecovery: true,
      portableRetentionMarkers: true,
      sdkSendReceiveSyncListing: true,
      draftAndLabelCreateReadList: true,
      gated: [
        'state/draft/label updates and deletes',
        'self-mail merges',
        'permanent mail deletion',
      ],
      unfinished: [
        'Map future CAS wire fields and conflict errors into commit, including atomic deletion-marker transitions',
      ],
    },
    coverage: {
      exercised: [
        'AtmailClient send/resumeSend/receive/syncMailbox/watchMailbox/getMail/listMail',
        'draft and label create/get/list',
        'process crash and network fault recovery',
        'real Spaces credential/MAC/digest verification and source retention independence',
      ],
      pendingUpstream: [
        'concurrent conditional edits',
        'self-mail merge races',
        'atomic deletion/replay races',
      ],
      notExercised: [
        'production OAuth/session provider',
        'public DID/handle resolver providers',
        'notification callback integration (adapter polls)',
      ],
    },
  }
  await writeFile(
    artifacts + '/capabilities.json',
    JSON.stringify(report, null, 2),
  )
  if (process.env.ATMAIL_STRICT_CAPABILITIES === '1') {
    assert.fail(
      'Conditional-write coverage remains blocked by upstream CAS; the SDK network adapter is implemented.',
    )
  }
  t.diagnostic(
    'SDK network adapter exercised. Conditional operations fail closed until upstream CAS is available.',
  )
})
