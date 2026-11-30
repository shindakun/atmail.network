import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import http from 'node:http'
import { afterEach, test } from 'node:test'
import { control } from '../../e2e/src/client.ts'
import type { Fault } from '../../e2e/src/faults.ts'
import type {
  Bootstrap,
  MailPage,
  Message,
  SendInput,
  SendJob,
} from './types.ts'

const origin = process.env.ATMAIL_DEMO_ORIGIN ?? 'http://127.0.0.1:4173'
const base = 'http://demo:4173'

function request(
  path: string,
  data?: unknown,
  headers: Record<string, string> = {},
) {
  // Node fetch rewrites Host; use HTTP directly to test the same host/origin
  // boundary as the browser while connecting over the private Compose network.
  return new Promise<Response>((resolve, reject) => {
    const req = http.request(
      base + path,
      {
        method: data === undefined ? 'GET' : 'POST',
        headers: {
          host: new URL(origin).host,
          origin,
          'content-type': 'application/json',
          ...headers,
        },
        signal: AbortSignal.timeout(30_000),
      },
      (res) => {
        let text = ''
        res.setEncoding('utf8')
        res.on('data', (chunk) => {
          text += chunk
        })
        res.on('error', reject)
        res.on('end', () => {
          const responseHeaders = new Headers()
          for (const [name, value] of Object.entries(res.headers)) {
            if (value !== undefined) {
              responseHeaders.set(
                name,
                Array.isArray(value) ? value.join(', ') : value,
              )
            }
          }
          resolve(
            new Response(text, {
              status: res.statusCode,
              headers: responseHeaders,
            }),
          )
        })
      },
    )
    req.on('error', reject)
    req.end(data === undefined ? undefined : JSON.stringify(data))
  })
}
async function api<T>(path: string, data?: unknown): Promise<T> {
  const response = await request('/api/' + path, data)
  assert(response.ok, `${response.status}: ${await response.clone().text()}`)
  return response.json() as Promise<T>
}
async function until<T>(read: () => Promise<T>, done: (value: T) => boolean) {
  const deadline = Date.now() + 25_000
  while (true) {
    const value = await read()
    if (done(value)) {
      return value
    }
    assert(Date.now() < deadline, 'Timed out waiting for the demo')
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
}
function finish(account: string, id: string) {
  return until(
    () => api<SendJob>(`accounts/${account}/sends/${id}`),
    (job) => job.state !== 'sending',
  )
}
function incoming(account: string, subject: string): Promise<Message[]> {
  return until(
    async () => {
      await api(`accounts/${account}/sync`, {})
      const page = await api<MailPage>(`accounts/${account}/mail?view=inbox`)
      return page.items.filter((item) => item.subject === subject)
    },
    (items) => items.length > 0,
  )
}
function compose(to: string[]): SendInput {
  return {
    id: randomUUID(),
    to,
    subject: 'Demo test ' + randomUUID(),
    text: 'Real SDK, real Spaces, separate PDSes.\n<script>Text stays text.</script>',
  }
}
afterEach(async () => {
  await control('faults', [])
})

test('demo starts three real accounts and exposes no session credentials', async () => {
  const config = await api<Bootstrap>('bootstrap')
  assert.equal(config.ready, true)
  assert.deepEqual(
    config.accounts.map((p) => p.id),
    ['alice', 'bob', 'carol'],
  )
  assert.equal(new Set(config.accounts.map((p) => p.pds)).size, 3)
  for (const person of config.accounts) {
    assert.match(person.did, /^did:web:account-\d+\.identity\.test$/)
    assert.deepEqual(Object.keys(person).sort(), ['did', 'id', 'name', 'pds'])
  }
  const html = await request('/')
  assert.equal(html.status, 200)
  assert.match(
    html.headers.get('content-security-policy')!,
    /script-src 'self'/,
  )
  assert.match(await html.text(), /app.js/)
  assert.equal((await request('/app.js')).status, 200)
})

test(
  'HTTP send fans out, deduplicates retries, saves Outbox, and supports a reply',
  { timeout: 60_000 },
  async () => {
    const input = compose(['bob', 'carol'])
    const duplicatePosts = await Promise.all([
      api<SendJob>('accounts/alice/send', input),
      api<SendJob>('accounts/alice/send', input),
    ])
    assert(duplicatePosts.every((job) => job.id === input.id))
    const sent = await finish('alice', input.id)
    assert.equal(sent.state, 'sent')
    for (const recipient of input.to) {
      const items = await incoming(recipient, input.subject)
      assert.equal(items.length, 1)
      assert.equal(items[0].text, input.text)
      assert.equal(items[0].sender.id, 'alice')
      assert.equal(items[0].placement, 'inbox')
    }
    const outbox = await api<MailPage>('accounts/alice/mail?view=outbox')
    assert.equal(
      outbox.items.filter((item) => item.key === sent.recordKey).length,
      1,
    )
    assert.equal(
      (await api<SendJob>('accounts/alice/send', input)).recordKey,
      sent.recordKey,
    )
    assert.equal(
      (await request('/api/accounts/alice/send', { ...input, text: 'Changed' }))
        .status,
      409,
    )
    assert.equal(
      (await request(`/api/accounts/bob/sends/${input.id}`)).status,
      404,
    )
    const original = (await incoming('bob', input.subject))[0]
    const reply = {
      ...compose(['alice']),
      subject: 'Re: ' + input.subject,
      replyTo: original.key,
    }
    await api('accounts/bob/send', reply)
    assert.equal((await finish('bob', reply.id)).state, 'sent')
    const received = (await incoming('alice', reply.subject))[0]
    assert.equal(received.sender.id, 'bob')
    assert.equal(received.history.length, 1)
    assert.equal(received.history[0].source, 'stored')
    assert.equal(received.history[0].content.text, input.text)
    // Bob's reply is in Outbox, but its parent is in his Inbox.
    const bobOutbox = await api<MailPage>('accounts/bob/mail?view=outbox')
    const outgoingReply = bobOutbox.items.find(
      (item) => item.subject === reply.subject,
    )!
    assert.equal(outgoingReply.history[0].source, 'stored')
  },
)

test(
  'lost publication response resumes one send without another delivery write',
  { timeout: 60_000 },
  async () => {
    const input = compose(['bob'])
    const tracesBefore = await control<unknown[]>('traces')
    await control('faults', [
      {
        id: 'demo-lost-response',
        target: 'pds-a.test',
        source: 'demo-alice',
        path: '/xrpc/com.atproto.space.createRecord',
        action: 'drop-response',
        remaining: 1,
      },
    ] satisfies Fault[])
    await api('accounts/alice/send', input)
    assert.equal((await finish('alice', input.id)).state, 'failed')
    await control('faults', [])
    await api(`accounts/alice/sends/${input.id}/resume`, {})
    const sent = await finish('alice', input.id)
    assert.equal(sent.state, 'sent')
    assert.equal((await incoming('bob', input.subject)).length, 1)
    const traces =
      await control<{ source: string; path: string; fault?: string }[]>(
        'traces',
      )
    const writes = traces
      .slice(tracesBefore.length)
      .filter(
        (trace) =>
          trace.source === 'demo-alice' &&
          trace.path === '/xrpc/com.atproto.space.createRecord',
      )
    assert.equal(writes.length, 1)
    assert.equal(writes[0].fault, 'demo-lost-response')
  },
)

test('demo rejects foreign origins, unknown hosts, and unsupported self-send', async () => {
  assert.equal(
    (
      await request(
        '/api/accounts/alice/sync',
        {},
        { origin: 'https://other.example' },
      )
    ).status,
    403,
  )
  assert.equal(
    (await request('/api/bootstrap', undefined, { host: 'other.example' }))
      .status,
    403,
  )
  assert.equal(
    (await request('/api/accounts/alice/send', compose(['alice']))).status,
    400,
  )
})

test(
  'adding Carol to a reply supplies earlier context without importing the ancestor as mail',
  { timeout: 60_000 },
  async () => {
    const input = compose(['bob'])
    await api('accounts/alice/send', input)
    assert.equal((await finish('alice', input.id)).state, 'sent')
    const parent = (await incoming('bob', input.subject))[0]
    const reply = {
      ...compose(['alice', 'carol']),
      subject: 'Re: ' + input.subject,
      replyTo: parent.key,
    }
    await api('accounts/bob/send', reply)
    assert.equal((await finish('bob', reply.id)).state, 'sent')
    const carol = (await incoming('carol', reply.subject))[0]
    const alice = (await incoming('alice', reply.subject))[0]
    assert.equal(carol.history.length, 1)
    assert.equal(carol.history[0].source, 'context')
    assert.equal(carol.history[0].sharedBy.id, 'bob')
    assert.equal(carol.history[0].content.text, input.text)
    assert.equal(alice.history.length, 1)
    assert.equal(alice.history[0].source, 'stored')
    assert.equal(alice.history[0].content.text, input.text)
    const carolInbox = await api<MailPage>('accounts/carol/mail?view=inbox')
    assert(!carolInbox.items.some((item) => item.key === parent.key))
  },
)
