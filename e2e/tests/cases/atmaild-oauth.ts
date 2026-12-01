import assert from 'node:assert/strict'
import { spawn, type ChildProcess } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { mkdtemp, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { after, before, describe, test } from 'node:test'
import { type Actor, createActor } from '../../src/client.ts'
import { publishLexicons } from '../../src/lexicons.ts'

// atmaild in OAuth mode, loopback client (docs/0008-m4-plan.md §6).
const port = 4180
const origin = `http://127.0.0.1:${port}`
let server: ChildProcess | undefined

async function call(
  method: 'GET' | 'POST',
  route: string,
  cookie?: string,
  body?: unknown,
) {
  const res = await fetch(origin + route, {
    method,
    redirect: 'manual',
    headers: {
      origin,
      ...(body === undefined ? {} : { 'content-type': 'application/json' }),
      ...(cookie ? { cookie } : {}),
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const text = await res.text()
  return {
    status: res.status,
    headers: res.headers,
    json: text ? JSON.parse(text) : undefined,
  }
}

async function approve(url: string, actor: Actor): Promise<string> {
  const child = spawn('atmail-e2eoauth', { stdio: ['pipe', 'pipe', 'inherit'] })
  let stdout = ''
  child.stdout!.setEncoding('utf8')
  child.stdout!.on('data', (chunk: string) => {
    stdout += chunk
  })
  const status = new Promise<number | null>((resolve, reject) => {
    child.on('error', reject)
    child.on('close', resolve)
  })
  child.stdin!.end(
    JSON.stringify({
      authorizeURL: url,
      identifier: actor.did,
      password: actor.password,
      caFile: '/pki/ca.pem',
      allowPrivate: true,
    }),
  )
  assert.equal(await status, 0, stdout)
  return JSON.parse(stdout).query
}

// Sign in through atmaild and return the session cookie.
async function signIn(actor: Actor): Promise<string> {
  const login = await call('POST', '/auth/login', undefined, {
    identifier: actor.did,
  })
  assert.equal(login.status, 200, JSON.stringify(login.json))
  const query = await approve(login.json.url, actor)
  const res = await fetch(origin + '/auth/callback?' + query, {
    redirect: 'manual',
  })
  assert.equal(res.status, 303)
  assert.equal(res.headers.get('location'), '/')
  const cookie = res.headers.get('set-cookie')!.split(';')[0]
  assert.match(cookie, /^atmaild=/)
  return cookie
}

async function setUp(cookie: string) {
  const boot = await call('GET', '/api/bootstrap', cookie)
  assert.equal(boot.json.auth, 'oauth')
  const [account] = boot.json.accounts
  assert.equal(account.setup, true)
  const blocked = await call('GET', `/api/accounts/${account.id}/mail`, cookie)
  assert.equal(blocked.status, 409)
  const done = await call(
    'POST',
    `/api/accounts/${account.id}/setup`,
    cookie,
    {},
  )
  assert.equal(done.status, 200, JSON.stringify(done.json))
  assert.equal(done.json.setup, undefined)
  return account.id as string
}

describe('atmaild oauth', () => {
  before(async () => {
    await publishLexicons()
    const dir = await mkdtemp(path.join(tmpdir(), 'atmaild-oauth-'))
    const key = path.join(dir, 'session.key')
    await writeFile(key, Buffer.alloc(32, 7).toString('hex') + '\n', {
      mode: 0o600,
    })
    server = spawn(
      'atmaild',
      [
        'serve',
        '-addr',
        `127.0.0.1:${port}`,
        '-origin',
        origin,
        '-db',
        path.join(dir, 'atmaild.db'),
        '-key-file',
        key,
        '-ca-file',
        '/pki/ca.pem',
        '-allow-private',
        '-poll',
        '0',
        '-log-errors',
      ],
      { stdio: ['ignore', 'inherit', 'inherit'] },
    )
    for (let i = 0; ; i++) {
      const ok = await fetch(origin + '/health')
        .then((r) => r.ok)
        .catch(() => false)
      if (ok) {
        break
      }
      assert.ok(i < 100, 'atmaild did not start')
      await new Promise((resolve) => setTimeout(resolve, 100))
    }
  })

  after(() => {
    server?.kill('SIGTERM')
  })

  test(
    'atmaild oauth: two users sign in, set up, and exchange mail',
    { timeout: 120_000 },
    async () => {
      const alice = await createActor('pds-a', 'oauth-alice')
      const bob = await createActor('pds-b', 'oauth-bob')
      const aliceCookie = await signIn(alice)
      const bobCookie = await signIn(bob)
      const aliceID = await setUp(aliceCookie)
      const bobID = await setUp(bobCookie)
      assert.notEqual(aliceID, bobID)

      // Each user reaches only their own account.
      const other = await call(
        'GET',
        `/api/accounts/${bobID}/mail`,
        aliceCookie,
      )
      assert.equal(other.status, 404)

      const id = randomUUID()
      const sent = await call(
        'POST',
        `/api/accounts/${aliceID}/send`,
        aliceCookie,
        {
          id,
          to: [bob.did],
          subject: 'Over OAuth',
          text: 'Hello Bob',
        },
      )
      assert.equal(sent.status, 202, JSON.stringify(sent.json))
      let job = sent.json
      for (let i = 0; job.state === 'sending' && i < 100; i++) {
        await new Promise((resolve) => setTimeout(resolve, 100))
        job = (
          await call('GET', `/api/accounts/${aliceID}/sends/${id}`, aliceCookie)
        ).json
      }
      assert.equal(job.state, 'sent', JSON.stringify(job))

      const synced = await call(
        'POST',
        `/api/accounts/${bobID}/sync`,
        bobCookie,
        {},
      )
      assert.equal(synced.status, 200, JSON.stringify(synced.json))
      const inbox = await call(
        'GET',
        `/api/accounts/${bobID}/mail?view=inbox`,
        bobCookie,
      )
      assert.equal(inbox.status, 200)
      // Alice is an unknown sender to Bob, so her mail is screened (D5).
      assert.equal(inbox.json.items.length, 0)

      // A reply from Bob makes Alice known to Bob's account and imports.
      const back = randomUUID()
      const reply = await call(
        'POST',
        `/api/accounts/${bobID}/send`,
        bobCookie,
        {
          id: back,
          to: [alice.did],
          subject: 'Back',
          text: 'Hello Alice',
        },
      )
      assert.equal(reply.status, 202, JSON.stringify(reply.json))

      let replyJob = reply.json
      for (let i = 0; replyJob.state === 'sending' && i < 100; i++) {
        await new Promise((resolve) => setTimeout(resolve, 100))
        replyJob = (
          await call('GET', `/api/accounts/${bobID}/sends/${back}`, bobCookie)
        ).json
      }
      assert.equal(replyJob.state, 'sent', JSON.stringify(replyJob))
      // Alice wrote to Bob, so Bob is known to Alice and his reply imports.
      const aliceSync = await call(
        'POST',
        `/api/accounts/${aliceID}/sync`,
        aliceCookie,
        {},
      )
      assert.equal(aliceSync.status, 200, JSON.stringify(aliceSync.json))
      const aliceInbox = await call(
        'GET',
        `/api/accounts/${aliceID}/mail?view=inbox`,
        aliceCookie,
      )
      assert.deepEqual(
        aliceInbox.json.items.map((m: { subject: string; text: string }) => [
          m.subject,
          m.text,
        ]),
        [['Back', 'Hello Alice']],
      )

      const out = await call('POST', '/auth/logout', aliceCookie, {})
      assert.equal(out.status, 200)
      const gone = await call(
        'GET',
        `/api/accounts/${aliceID}/mail`,
        aliceCookie,
      )
      assert.equal(gone.status, 401)
    },
  )
})
