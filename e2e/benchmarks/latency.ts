import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { appendFile, readFile, writeFile } from 'node:fs/promises'
import { performance } from 'node:perf_hooks'
import type { Envelope } from '@atmail/sdk'
import {
  control,
  createActor,
  type Actor,
  type PdsName,
} from '../src/client.ts'
import { sdkFor } from '../src/sdk.ts'
import { artifacts, eventually, type Trace } from '../tests/support.ts'
import {
  aggregate,
  milestones,
  type DeliveryTiming,
  type Mode,
  type Sample,
} from './stats.ts'

const topologies = {
  colocated: { senders: ['pds-a'], recipients: ['pds-a'] },
  split: { senders: ['pds-a'], recipients: ['pds-b'] },
  'fan-out': { senders: ['pds-a'], recipients: ['pds-b', 'pds-c'] },
  'fan-in': { senders: ['pds-a', 'pds-b'], recipients: ['pds-c'] },
} satisfies Record<string, { senders: PdsName[]; recipients: PdsName[] }>
type Topology = keyof typeof topologies

const args = new Map<string, string>()
for (const arg of process.argv.slice(2)) {
  const match = /^--(samples|delays|topologies|modes|poll-ms)=(.+)$/.exec(arg)
  assert(match && !args.has(match[1]), 'Unknown or repeated option: ' + arg)
  args.set(match[1], match[2])
}
const samplesPerCell = Number(args.get('samples') ?? 20)
const delays = (args.get('delays') ?? '0,25,100').split(',').map(Number)
const selected = (
  args.get('topologies') ?? Object.keys(topologies).join(',')
).split(',')
const modes = (args.get('modes') ?? 'cold,warm').split(',')
const pollIntervalMs = Number(args.get('poll-ms') ?? 50)
assert(
  Number.isInteger(samplesPerCell) &&
    samplesPerCell >= 1 &&
    samplesPerCell <= 100,
)
assert(
  delays.length &&
    delays.every((ms) => Number.isInteger(ms) && ms >= 0 && ms <= 1000),
)
assert(
  selected.length && selected.every((name) => Object.hasOwn(topologies, name)),
)
assert(
  modes.length && modes.every((mode) => mode === 'cold' || mode === 'warm'),
)
assert(
  Number.isInteger(pollIntervalMs) &&
    pollIntervalMs > 0 &&
    pollIntervalMs <= 30_000,
)
for (const values of [delays, selected, modes]) {
  assert.equal(
    new Set<string | number>(values).size,
    values.length,
    'Duplicate configuration values',
  )
}

const config = {
  samplesPerCell,
  delaysMs: delays,
  topologies: selected,
  modes,
  pollIntervalMs,
  textBytes: 1024,
  attachmentBytes: 16 * 1024,
  attachmentMimeType: 'text/plain',
  snapshotPageSize: 100,
}
const startedAt = new Date().toISOString()
const run = JSON.parse(await readFile(artifacts + '/run.json', 'utf8'))
const samples: Sample[] = []
let completed = false
let failure: string | undefined

function createClient(actor: Actor, mailbox: string, store: string) {
  const sdk = sdkFor(actor, mailbox, store)
  // Correctness tests stress one-item pages. Benchmark the production default.
  sdk.adapter.network.options.pageSize = 100
  return sdk
}
type Client = ReturnType<typeof createClient>
interface Participant {
  actor: Actor
  mailbox: string
  store: string
  sdk: Client
}

async function participant(actor: Actor, key: string): Promise<Participant> {
  const mailbox = await actor.createSpace('mailbox', key)
  const store = await actor.createSpace('store', key)
  await actor.call(
    'com.atproto.repo.putRecord',
    {
      repo: actor.did,
      collection: 'network.atmail.declaration',
      rkey: 'self',
      record: { $type: 'network.atmail.declaration', versions: [1], mailbox },
      validate: false,
    },
    'POST',
  )
  return { actor, mailbox, store, sdk: createClient(actor, mailbox, store) }
}

function content() {
  return {
    text: 'x'.repeat(config.textBytes),
    attachments: [
      {
        name: 'payload.txt',
        mimeType: 'text/plain',
        // A stable text prefix avoids accidental file-signature/MIME sniffing.
        bytes: new TextEncoder().encode(
          ('Atmail latency payload ' + randomUUID() + '\n').padEnd(
            config.attachmentBytes,
            'x',
          ),
        ),
      },
    ],
  }
}

async function measure(
  topology: Topology,
  actors: { senders: Actor[]; recipients: Actor[] },
  mode: Mode,
  delayMs: number,
  iteration: number,
): Promise<Sample> {
  await control('reset', {})
  const key = `${topology}-${mode}-${delayMs}-${iteration}`
  const senders: Participant[] = []
  const recipients: Participant[] = []
  for (const actor of actors.senders) {
    senders.push(await participant(actor, key))
  }
  for (const actor of actors.recipients) {
    recipients.push(await participant(actor, key))
  }
  const to = recipients.map((p) => p.actor.did)

  // Every round starts with the same small history, including for cold clients.
  // This also warms server-side work without including setup in delivery latency.
  await Promise.all(senders.map((p) => p.sdk.client.send({ to, ...content() })))
  for (const p of recipients) {
    await eventually(
      async () => {
        await p.sdk.client.syncMailbox()
        return (await p.sdk.client.listMail()).items.length
      },
      (count) => count === senders.length,
    )
  }
  if (mode === 'cold') {
    for (const p of [...senders, ...recipients]) {
      p.sdk = createClient(p.actor, p.mailbox, p.store)
    }
  }

  const timings = new Map<string, DeliveryTiming>()
  const retained = new Map<string, DeliveryTiming>()
  const sendTimes: number[] = []
  let start = 0
  const elapsed = () => performance.now() - start

  for (const [sender, p] of senders.entries()) {
    const adapter = p.sdk.adapter
    const publish = adapter.publishDelivery.bind(adapter)
    adapter.publishDelivery = async (delivery, blobs) => {
      const recipient = recipients.findIndex(
        (p) => p.mailbox === delivery.recipient.mailbox,
      )
      assert(recipient >= 0)
      const timing = { sender, recipient, deliveryKey: delivery.recordKey }
      assert(!timings.has(delivery.uri))
      timings.set(delivery.uri, timing)
      const { sender: author, messageId } = (
        delivery.value.envelope as Envelope
      ).contents
      retained.set(`${recipient}/${author}/${messageId}`, timing)
      return publish(delivery, blobs)
    }
    const session = p.sdk.session
    const fetchHandler = session.fetchHandler.bind(session)
    session.fetchHandler = async (path, init) => {
      const response = await fetchHandler(path, init)
      if (path === '/xrpc/com.atproto.space.createRecord' && response.ok) {
        assert.equal(typeof init?.body, 'string')
        const body = JSON.parse(init!.body as string)
        if (body.collection === 'network.atmail.delivery') {
          const uri = `${body.space}/${body.repo}/${body.collection}/${body.rkey}`
          const timing = timings.get(uri)
          assert(timing && timing.publication === undefined)
          timing.publication = elapsed()
        }
      }
      return response
    }
  }
  for (const p of recipients) {
    const source = p.sdk.adapter.mailboxSync
    const notice = (
      space: string,
      repo: string,
      records: Iterable<{
        collection: string
        rkey: string
        cid: string | null
      }>,
    ) => {
      const now = elapsed()
      for (const record of records) {
        if (record.cid === null) {
          continue
        }
        const timing = timings.get(
          `${space}/${repo}/${record.collection}/${record.rkey}`,
        )
        if (timing && timing.discovery === undefined) {
          timing.discovery = now
        }
      }
    }
    // Observe verified data at the real source boundary. Full snapshots contain
    // envelopes inline; deltas may need a later getDelivery call, so instrument both.
    const getRepo = source.getRepo.bind(source)
    source.getRepo = async (...args) => {
      const snapshot = await getRepo(...args)
      assert(
        Array.isArray(snapshot.records),
        'Expected the built-in buffered snapshot',
      )
      notice(snapshot.space, snapshot.repo, snapshot.records)
      return snapshot
    }
    const listRepoOps = source.listRepoOps.bind(source)
    source.listRepoOps = async (...args) => {
      const page = await listRepoOps(...args)
      notice(page.space, page.repo, page.operations)
      return page
    }
  }

  const targets = [
    'pds-a.test',
    'pds-b.test',
    'pds-c.test',
    ...actors.senders,
    ...actors.recipients,
  ].map((target) =>
    typeof target === 'string' ? target : target.did.slice('did:web:'.length),
  )
  await control('reset', {})
  await control(
    'faults',
    delayMs === 0
      ? []
      : targets.map((target) => ({
          id: 'latency-' + target,
          target,
          action: 'delay',
          delayMs,
        })),
  )
  const payloads = senders.map(() => content())
  const controller = new AbortController()
  const timeout = setTimeout(
    () => controller.abort(new Error('Benchmark round timed out')),
    120_000,
  )
  let watchers: Promise<void>[] = []
  let traces: Trace[]
  start = performance.now()
  try {
    watchers = recipients.map(async (p, recipient) => {
      let count = 0
      for await (const item of p.sdk.client.watchMailbox({
        signal: controller.signal,
        pollIntervalMs,
      })) {
        const now = elapsed()
        const envelope = item.envelope as Envelope
        const { sender: author, messageId } = envelope.contents
        const timing = retained.get(`${recipient}/${author}/${messageId}`)
        assert(
          timing && timing.retention === undefined,
          'Unexpected or duplicate import',
        )
        timing.retention = now
        assert.equal(envelope.contents.body.$type, 'network.atmail.markdown')
        assert.equal(envelope.attachments[0].size, config.attachmentBytes)
        if (++count === senders.length) {
          break
        }
      }
      assert.equal(count, senders.length, 'Missing retained delivery')
    })
    const sending = senders.map(async (p, sender) => {
      try {
        const result = await p.sdk.client.send({ to, ...payloads[sender] })
        sendTimes.push(elapsed())
        assert.equal(result.status, 'sent')
      } catch (error) {
        controller.abort(error)
        throw error
      }
    })
    await Promise.all([...watchers, ...sending])
    // Snapshot the evidence while delay rules are still active.
    traces = await control<Trace[]>('traces')
  } finally {
    controller.abort()
    clearTimeout(timeout)
    await Promise.allSettled(watchers)
    await control('faults', [])
  }

  assert.equal(timings.size, senders.length * recipients.length)
  for (const timing of timings.values()) {
    for (const phase of ['publication', 'discovery', 'retention'] as const) {
      assert(
        Number.isFinite(timing[phase]) && timing[phase]! >= 0,
        'Missing milestone: ' + phase,
      )
    }
    assert(timing.retention! >= timing.discovery!)
  }
  const deliveries = [...timings.values()] as Required<DeliveryTiming>[]
  if (delayMs > 0) {
    assert(
      traces.some(
        (t) => t.source.startsWith('bench-') && t.fault?.startsWith('latency-'),
      ),
    )
    assert(
      traces
        .filter((t) => targets.includes(t.target))
        .every((t) => t.fault?.startsWith('latency-')),
      'A benchmark route bypassed the delay',
    )
  }
  const requests = new Map<string, Sample['requests'][number]>()
  for (const { source, target, path } of traces) {
    const key = JSON.stringify([source, target, path])
    const entry = requests.get(key) ?? { source, target, path, count: 0 }
    entry.count++
    requests.set(key, entry)
  }
  return {
    topology,
    mode,
    delayMs,
    iteration,
    deliveries,
    milestones: {
      publication: Math.max(...deliveries.map((d) => d.publication)),
      discovery: Math.max(...deliveries.map((d) => d.discovery)),
      retention: Math.max(...deliveries.map((d) => d.retention)),
      send: Math.max(...sendTimes),
    },
    requests: [...requests.values()],
  }
}

async function saveReport() {
  const groups = aggregate(samples)
  const report = {
    completed,
    failure,
    startedAt,
    updatedAt: new Date().toISOString(),
    config,
    run,
    runtime: {
      node: process.version,
      platform: process.platform,
      arch: process.arch,
    },
    samples: samples.length,
    deliveries: samples.reduce(
      (sum, sample) => sum + sample.deliveries.length,
      0,
    ),
    groups,
  }
  await writeFile(
    artifacts + '/latency.json',
    JSON.stringify(report, null, 2) + '\n',
  )
  const rows = groups.map((group) => {
    const times = milestones.map(
      (key) =>
        `${group.milestones[key].p50.toFixed(0)} / ${group.milestones[key].p95.toFixed(0)}`,
    )
    return `| ${group.topology} | ${group.mode} | ${group.delayMs} | ${group.samples} | ${times.join(' | ')} |`
  })
  await writeFile(
    artifacts + '/latency.md',
    [
      '# Atmail delivery latency',
      '',
      `Completed: ${completed}. Samples: ${report.samples}. Retained deliveries: ${report.deliveries}.`,
      `Started: ${startedAt}. Node: ${process.version} (${process.platform}/${process.arch}).`,
      '',
      'All timings are **milliseconds from concurrent send/watch start**, reported as **p50 / p95**.',
      'For fan-in/out, each sample measures the last required delivery (two deliveries per sample).',
      '',
      '| Topology | Clients | Added request delay (ms) | Samples | Publication | Discovery | Retention | Send returned |',
      '| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |',
      ...rows,
      '',
      'Publication: sender receives a successful delivery-create response from its PDS.',
      'Discovery: recipient SDK receives a verified mailbox snapshot or delta containing the delivery.',
      'Retention: watch yields the mail after verified blob retention and the atomic store write.',
      'Send returned: sender SDK finishes all publications and saves the outgoing copy.',
      'These are cumulative milestones, not additive durations; discovery can precede the publication acknowledgment.',
      '',
      `Payload: ${config.textBytes} bytes of Markdown plus a unique ${config.attachmentBytes}-byte text attachment per message.`,
      `Watch interval: ${pollIntervalMs} ms. The usual 30-second default polling wait is not represented.`,
      'Each round has fresh spaces and one preexisting message per sender, created and synced before timing.',
      'Warm retains those SDK instances and credentials/progress; cold replaces them with fresh instances.',
      'Cold excludes login and does not restart Node, TLS connection pools, or PDSes. Servers and authenticated sessions are warm.',
      'Delay is added once before forwarding each HTTPS request, including DID lookups and PDS-to-PDS requests.',
      'It is not a TCP/RTT, bandwidth, packet-loss, or geographic network simulation. Control/setup traffic is outside timing.',
      'Cells run serially; cold/warm ordering alternates between rounds. Fan-in sends are concurrent; fan-out uses normal SDK publication ordering.',
      'The p95 estimator is nearest-rank. Twenty samples per cell describe this run, not a production tail-latency SLO.',
      '',
    ].join('\n'),
  )
}

try {
  await saveReport()
  for (const topology of selected as Topology[]) {
    const layout = topologies[topology]
    const actors = { senders: [] as Actor[], recipients: [] as Actor[] }
    for (const [role, hosts] of Object.entries(layout) as [
      'senders' | 'recipients',
      PdsName[],
    ][]) {
      for (const [index, host] of hosts.entries()) {
        actors[role].push(
          await createActor(host, `bench-${topology}-${role}-${index}`),
        )
      }
    }
    for (const delayMs of delays) {
      for (let iteration = 0; iteration < samplesPerCell; iteration++) {
        // Alternate order to reduce systematic warm/cold ordering bias.
        const order = iteration % 2 ? [...modes].reverse() : modes
        for (const mode of order as Mode[]) {
          const sample = await measure(
            topology,
            actors,
            mode,
            delayMs,
            iteration,
          )
          samples.push(sample)
          await appendFile(
            artifacts + '/latency-samples.jsonl',
            JSON.stringify(sample) + '\n',
          )
          await saveReport()
          console.log(
            `${topology} ${mode} +${delayMs}ms ${iteration + 1}/${samplesPerCell}: published ${sample.milestones.publication.toFixed(0)}ms, discovered ${sample.milestones.discovery.toFixed(0)}ms, retained ${sample.milestones.retention.toFixed(0)}ms`,
          )
        }
      }
    }
  }
  completed = true
} catch (error) {
  failure = error instanceof Error ? error.stack : String(error)
  throw error
} finally {
  await control('faults', []).catch(() => {})
  await saveReport()
}
console.log(
  `Completed ${samples.length} rounds. Results: /artifacts/latency.json and latency.md`,
)
