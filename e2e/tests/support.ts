import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { readFile, writeFile, rename } from 'node:fs/promises'
import { createActor, rpc, RpcError, type PdsName } from '../src/client.ts'

export const artifacts = process.env.ARTIFACT_DIRECTORY ?? '/artifacts'
const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))
export interface Trace {
  source: string
  target: string
  path: string
  fault?: string
  forwarded: boolean
  status?: number
  duplicateStatus?: number
}

export async function eventually<T>(
  read: () => Promise<T>,
  ready: (value: T) => boolean,
  timeout = 15_000,
): Promise<T> {
  const until = Date.now() + timeout
  let last: unknown
  do {
    try {
      const value = await read()
      if (ready(value)) {
        return value
      }
      last = value
    } catch (error) {
      last = error
    }
    await pause(200)
  } while (Date.now() < until)
  assert.fail(
    'Convergence deadline exceeded: ' +
      (last instanceof Error ? last.message : JSON.stringify(last)),
  )
}

export async function fixture(
  senderPds: PdsName = 'pds-a',
  receiverPds: PdsName = 'pds-b',
) {
  const sender = await createActor(senderPds, 'sender')
  const recipient = await createActor(receiverPds, 'client-a')
  const mailbox = await recipient.createSpace('mailbox')
  const store = await recipient.createSpace('store')
  await recipient.call(
    'com.atproto.repo.putRecord',
    {
      repo: recipient.did,
      collection: 'network.atmail.declaration',
      rkey: 'self',
      record: { $type: 'network.atmail.declaration', versions: [1], mailbox },
      validate: false,
    },
    'POST',
  )
  const credential = await recipient.authorize(mailbox)
  return { sender, recipient, mailbox, store, credential }
}

export async function restart(
  service: PdsName,
  mode: 'restart' | 'crash' = 'restart',
) {
  const id = randomUUID()
  await writeFile(
    artifacts + '/restart-request.tmp',
    JSON.stringify({ id, service, mode }),
  )
  await rename(
    artifacts + '/restart-request.tmp',
    artifacts + '/restart-request.json',
  )
  await eventually(
    async () =>
      JSON.parse(await readFile(artifacts + '/' + id + '.json', 'utf8')),
    (value) => {
      assert(value.ok, 'Container restart failed')
      assert.equal(value.mode, mode)
      return true
    },
    60_000,
  )
  await eventually(
    () => rpc('https://' + service + '.test', '_health'),
    () => true,
    30_000,
  )
}

/** Ignore the space's own policy records when asserting Atmail retention. */
export async function retainedRecords(f: Awaited<ReturnType<typeof fixture>>) {
  const credential = await f.recipient.authorize(f.store)
  const snapshot = await credential
    .snapshot(f.recipient.did)
    .catch((error: unknown) => {
      // A newly created personal space has no repo until its first write.
      if (error instanceof RpcError && error.error === 'RepoNotFound') {
        return { records: [] }
      }
      throw error
    })
  return snapshot.records.filter((record) =>
    ['network.atmail.mail', 'network.atmail.state'].includes(record.collection),
  )
}
