import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { test } from 'node:test'
import { P256Keypair } from '@atproto/crypto'
import { prepare, publish } from '../../src/client.ts'
import { fixture } from '../support.ts'

// The Go read client, run as a separate program (docs/0003-m1-plan.md §6.4).
async function goRead(
  input: Record<string, unknown>,
): Promise<{ status: number | null; out: Record<string, unknown> }> {
  const child = spawn('atmail-e2eread', { stdio: ['pipe', 'pipe', 'inherit'] })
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

const hex = (bytes: Uint8Array) => Buffer.from(bytes).toString('hex')

test(
  'go reader: reads and verifies a delivery the SDK published',
  { timeout: 60_000 },
  async () => {
    const f = await fixture()
    const credential = await f.recipient.authorize(f.mailbox, undefined, {
      exportable: true,
    })
    const { delivery } = await prepare(f.sender, f.recipient, f.mailbox)
    await publish(f.sender, delivery)
    const verified = await credential.record(f.sender.did, delivery.recordKey)

    const input = {
      space: f.mailbox,
      writer: f.sender.did,
      collection: 'network.atmail.delivery',
      rkey: delivery.recordKey,
      credential: credential.token,
      credentialKey: hex(await credential.key.export()),
      caFile: '/pki/ca.pem',
      allowPrivate: true,
    }
    const read = await goRead(input)
    assert.equal(read.status, 0, JSON.stringify(read.out))
    assert.equal(read.out.uri, verified.uri)
    assert.equal(read.out.cid, verified.cid)
    assert.deepEqual(read.out.value, verified.value)

    // A record that does not exist is an XRPC error, not a result.
    const missing = await goRead({
      ...input,
      rkey: '0'.repeat(64),
    })
    assert.equal(missing.status, 1)
    assert.match(String(missing.out.error), /RecordNotFound/)

    // The private e2e network is refused unless allowed.
    const blocked = await goRead({ ...input, allowPrivate: false })
    assert.equal(blocked.status, 1)
    assert.match(String(blocked.out.error), /private network address/)

    // A key the credential does not name is refused before any request.
    const other = await P256Keypair.create({ exportable: true })
    const unbound = await goRead({
      ...input,
      credentialKey: hex(await other.export()),
    })
    assert.equal(unbound.status, 1)
    assert.match(String(unbound.out.error), /bound to/)
  },
)
