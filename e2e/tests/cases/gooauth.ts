import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { readdir, readFile } from 'node:fs/promises'
import { test } from 'node:test'
import { createActor, rpc } from '../../src/client.ts'
import { publishLexicons } from '../../src/lexicons.ts'
import { fixture } from '../support.ts'

async function goTool(
  command: string,
  input: Record<string, unknown>,
): Promise<{ status: number | null; out: Record<string, unknown> }> {
  const child = spawn(command, { stdio: ['pipe', 'pipe', 'inherit'] })
  let stdout = ''
  child.stdout.setEncoding('utf8')
  child.stdout.on('data', (chunk: string) => {
    stdout += chunk
  })
  const status = new Promise<number | null>((resolve, reject) => {
    child.on('error', reject)
    child.on('close', resolve)
  })
  child.stdin.end(JSON.stringify(input))
  return { status: await status, out: JSON.parse(stdout) }
}

// OAuth with the atmaild scopes (docs/0008-m4-plan.md §4.2, §7 step 1).
test(
  'go oauth: an OAuth session with the atmaild scopes runs every Atmail call',
  { timeout: 120_000 },
  async (t) => {
    await publishLexicons()
    const f = await fixture('pds-a', 'pds-b')
    const signedIn = await goTool('atmail-e2eoauth', {
      authServer: f.sender.endpoint,
      identifier: f.sender.did,
      password: f.sender.password,
      caFile: '/pki/ca.pem',
      allowPrivate: true,
      to: f.recipient.did,
    })
    assert.equal(signedIn.status, 0, JSON.stringify(signedIn.out))
    t.diagnostic('granted scopes: ' + JSON.stringify(signedIn.out.scopes))
    const uri = (signedIn.out.deliveries as Record<string, string>)[
      f.recipient.did
    ]
    assert.ok(uri)
    const received = await goTool('atmail-e2email', {
      action: 'receive',
      pds: f.recipient.endpoint,
      identifier: f.recipient.did,
      password: f.recipient.password,
      mailbox: f.mailbox,
      store: f.store,
      caFile: '/pki/ca.pem',
      allowPrivate: true,
      uri,
    })
    assert.equal(received.status, 0, JSON.stringify(received.out))
    assert.equal(received.out.status, 'received')
  },
)

// The publish tool for the atmail.network domain owner (docs/0009).
test(
  'atmaild lexicons publish writes every Atmail Lexicon',
  { timeout: 60_000 },
  async () => {
    const owner = await createActor('pds-b', 'publisher')
    const child = spawn(
      'atmaild',
      [
        'lexicons',
        'publish',
        '-pds',
        owner.endpoint,
        '-identifier',
        owner.did,
        '-ca-file',
        '/pki/ca.pem',
        '-allow-private',
      ],
      {
        stdio: ['ignore', 'pipe', 'inherit'],
        env: { ...process.env, ATMAIL_PASSWORD: owner.password },
      },
    )
    let stdout = ''
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', (chunk: string) => {
      stdout += chunk
    })
    const status = await new Promise<number | null>((resolve, reject) => {
      child.on('error', reject)
      child.on('close', resolve)
    })
    assert.equal(status, 0, stdout)
    assert.match(
      stdout,
      new RegExp('_lexicon.atmail.network.*did=' + owner.did),
    )
    const root = new URL('../../../lexicons/network/atmail/', import.meta.url)
    let count = 0
    for (const dir of [root, new URL('adapter/', root)]) {
      for (const file of await readdir(dir)) {
        if (!file.endsWith('.json')) {
          continue
        }
        const doc = JSON.parse(await readFile(new URL(file, dir), 'utf8'))
        const got = await rpc<{ value: Record<string, unknown> }>(
          owner.endpoint,
          'com.atproto.repo.getRecord',
          {
            repo: owner.did,
            collection: 'com.atproto.lexicon.schema',
            rkey: doc.id,
          },
        )
        assert.deepEqual(got.value, {
          $type: 'com.atproto.lexicon.schema',
          ...doc,
        })
        count++
      }
    }
    assert.ok(count > 0)
  },
)
