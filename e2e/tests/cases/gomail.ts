import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { test } from 'node:test'
import type { SpaceRefString } from '@atproto/syntax'
import type { Actor } from '../../src/client.ts'
import { sdkFor } from '../../src/sdk.ts'
import { fixture } from '../support.ts'

// The Go library, run as a separate program (docs/0004-m2-plan.md §6).
async function goMail(
  input: Record<string, unknown>,
): Promise<{ status: number | null; out: Record<string, unknown> }> {
  const child = spawn('atmail-e2email', { stdio: ['pipe', 'pipe', 'inherit'] })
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

function account(actor: Actor, mailbox: string, store: string) {
  return {
    pds: actor.endpoint,
    identifier: actor.did,
    password: actor.password,
    mailbox,
    store,
    caFile: '/pki/ca.pem',
    allowPrivate: true,
  }
}

async function senderSpaces(actor: Actor) {
  return {
    mailbox: await actor.createSpace('mailbox'),
    store: await actor.createSpace('store'),
  }
}

test(
  'go mail: Go sends across split PDSes and Go imports',
  { timeout: 120_000 },
  async () => {
    const f = await fixture('pds-a', 'pds-b')
    const s = await senderSpaces(f.sender)
    const sent = await goMail({
      action: 'send',
      ...account(f.sender, s.mailbox, s.store),
      message: {
        to: [f.recipient.did],
        subject: 'From Go',
        text: 'Hello **Bob**',
        attachments: [
          {
            name: 'note.txt',
            mimeType: 'text/plain',
            base64: Buffer.from('A Go attachment').toString('base64'),
          },
        ],
      },
    })
    assert.equal(sent.status, 0, JSON.stringify(sent.out))
    const uri = (sent.out.deliveries as Record<string, string>)[f.recipient.did]
    assert.ok(uri)

    const receive = {
      action: 'receive',
      ...account(f.recipient, f.mailbox, f.store),
      uri,
    }
    const got = await goMail(receive)
    assert.equal(got.status, 0, JSON.stringify(got.out))
    assert.equal(got.out.status, 'received')
    assert.equal(got.out.recordKey, sent.out.recordKey)

    const again = await goMail(receive)
    assert.equal(again.status, 0, JSON.stringify(again.out))
    assert.equal(again.out.status, 'duplicate')
  },
)

test(
  'go mail: the SDK sends and Go imports; Go sends and the SDK imports',
  { timeout: 120_000 },
  async () => {
    const f = await fixture('pds-a', 'pds-b')
    const s = await senderSpaces(f.sender)

    // SDK to Go.
    const checkpoints: { prepared: { deliveries: { uri: string }[] } }[] = []
    const { client: sdkSender } = sdkFor(f.sender, s.mailbox, s.store, {
      saveCheckpoint: async (checkpoint) => {
        checkpoints.push(structuredClone(checkpoint))
      },
    })
    const sdkSent = await sdkSender.send({
      to: [f.recipient.did],
      subject: 'From the SDK',
      text: 'Hello from TypeScript',
    })
    const sdkUri = checkpoints.at(-1)!.prepared.deliveries[0].uri
    const goGot = await goMail({
      action: 'receive',
      ...account(f.recipient, f.mailbox, f.store),
      uri: sdkUri,
    })
    assert.equal(goGot.status, 0, JSON.stringify(goGot.out))
    assert.equal(goGot.out.status, 'received')
    assert.equal(goGot.out.recordKey, sdkSent.recordKey)

    // Go to SDK.
    const goSent = await goMail({
      action: 'send',
      ...account(f.sender, s.mailbox, s.store),
      message: {
        to: [f.recipient.did],
        subject: 'From Go',
        text: 'Hello from Go',
      },
    })
    assert.equal(goSent.status, 0, JSON.stringify(goSent.out))
    const goUri = (goSent.out.deliveries as Record<string, string>)[
      f.recipient.did
    ]
    const { client: sdkRecipient } = sdkFor(
      f.recipient,
      f.mailbox as SpaceRefString,
      f.store,
    )
    const sdkGot = await sdkRecipient.receive(goUri)
    assert.equal(sdkGot.status, 'received')
    assert.equal(
      sdkGot.status === 'received' ? sdkGot.mail.recordKey : '',
      goSent.out.recordKey,
    )
  },
)
