// Runs the demo on atmaild instead of the Node server (docs/0005-m3-plan.md §5).
// It provisions the same three accounts as backend.ts, hands their password
// sessions to atmaild through a dev account file, and starts atmaild serve.
// Use it with `node e2e/run.mjs --demo-test --atmaild`.
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { mkdtemp, writeFile } from 'node:fs/promises'
import http from 'node:http'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createActor, type PdsName } from '../../e2e/src/client.ts'

const origin = process.env.ATMAIL_DEMO_ORIGIN ?? 'http://127.0.0.1:4173'
const people: [string, string, PdsName][] = [
  ['alice', 'Alice', 'pds-a'],
  ['bob', 'Bob', 'pds-b'],
  ['carol', 'Carol', 'pds-c'],
]

const accounts = []
for (const [id, name, pds] of people) {
  const actor = await createActor(pds, 'demo-' + id)
  const mailbox = await actor.createSpace('mailbox')
  const store = await actor.createSpace('store')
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
  accounts.push({
    id,
    name,
    did: actor.did,
    pds,
    endpoint: actor.endpoint,
    password: actor.password,
    mailbox,
    store,
    source: 'demo-' + id,
  })
}

const dir = await mkdtemp(path.join(tmpdir(), 'atmaild-'))
const accountsFile = path.join(dir, 'accounts.json')
await writeFile(accountsFile, JSON.stringify(accounts), { mode: 0o600 })

const child = spawn(
  'atmaild',
  [
    'serve',
    '-addr',
    ':4173',
    '-origin',
    origin,
    '-db',
    path.join(dir, 'atmaild.db'),
    '-dev-accounts',
    accountsFile,
    '-ui',
    fileURLToPath(new URL('./dist', import.meta.url)),
    '-ca-file',
    '/pki/ca.pem',
    '-allow-private',
    '-poll',
    '2s',
    '-log-errors',
  ],
  { stdio: 'inherit' },
)
for (const signal of ['SIGINT', 'SIGTERM'] as const) {
  process.on(signal, () => child.kill(signal))
}
child.on('exit', (code) => {
  process.exit(code ?? 1)
})

// The API as the browser calls it: same Host and Origin.
function api(path: string, body?: unknown) {
  return new Promise<number>((resolve, reject) => {
    const req = http.request(
      'http://127.0.0.1:4173' + path,
      {
        method: body === undefined ? 'GET' : 'POST',
        headers: {
          host: new URL(origin).host,
          origin,
          'content-type': 'application/json',
        },
      },
      (res) => {
        res.resume()
        res.on('end', () => resolve(res.statusCode ?? 0))
      },
    )
    req.on('error', reject)
    req.end(body === undefined ? undefined : JSON.stringify(body))
  })
}

// Send the Node demo's welcome messages through atmaild once it is ready.
for (let i = 0; ; i++) {
  if ((await api('/health').catch(() => 0)) === 200) {
    break
  }
  if (i === 150) {
    throw new Error('atmaild did not become ready')
  }
  await new Promise((resolve) => setTimeout(resolve, 200))
}
const welcome: [string, string[], string, string][] = [
  [
    'bob',
    ['alice'],
    'A first hello',
    'Hi Alice,\n\nYour new mailbox is ready. Send a reply, or switch over to my account to see the conversation from this side.\n\nTalk soon,\nBob',
  ],
  [
    'carol',
    ['alice'],
    'Lunch on Friday?',
    'Hey Alice,\n\nWould you be up for lunch on Friday? I found a little place near the park that looks worth trying.\n\nHow does 12:30 sound?\n\nCarol',
  ],
  [
    'alice',
    ['bob', 'carol'],
    'Good to have everyone here',
    'Hi Bob and Carol,\n\nWelcome! I thought I would send one note to both of you to get us started.\n\nPick an account from the sidebar, take a look around, and send something back.\n\nAlice',
  ],
]
for (const [from, to, subject, text] of welcome) {
  const status = await api(`/api/accounts/${from}/send`, {
    id: randomUUID(),
    to,
    subject,
    text,
  })
  if (status !== 202) {
    console.error(`Welcome message from ${from} returned ${status}`)
  }
}
