import assert from 'node:assert/strict'
import { readBounded, readJson } from './body.ts'
import { randomUUID } from 'node:crypto'
import { P256Keypair, Secp256k1Keypair } from '@atproto/crypto'
import { createServiceJwt } from '@atproto/xrpc-server'
import { jsonToLex, lexToJson, type JsonValue } from '@atproto/lex-json'
import { parseCid } from '@atproto/lex-data'
import {
  COMMIT_MAC_PROFILE,
  RECORD_MAC_PROFILE,
  RepoCommit,
  createSpaceSigHeaders,
  encapsulate,
  formatMacRequest,
  verifyCommit,
  verifyRecord,
  verifyRepoStarFull,
  type SpaceCommit,
  type VerifiedRecord,
} from '@atproto/space'
import {
  SpaceRef,
  type DidString,
  type SpaceRefString,
  type SpaceAtUriString,
  type NsidString,
  type RecordKeyString,
} from '@atproto/syntax'
import {
  createDraft,
  finalizeDraft,
  prepareSend,
  recordCid,
  inspectDelivery,
  validateBlob,
  type PreparedDelivery,
  type AttachmentData,
  type Envelope,
  ceilings,
} from '@atmail/sdk'

import { RpcError } from '@atmail/sdk'
import { sdkFor } from './sdk.ts'

export { RpcError }

export async function rpc<T>(
  endpoint: string,
  lxm: string,
  input: Record<string, unknown> = {},
  options: {
    method?: 'GET' | 'POST'
    bodyless?: boolean
    headers?: HeadersInit
    source?: string
    signal?: AbortSignal
  } = {},
): Promise<T> {
  const url = new URL('/xrpc/' + lxm, endpoint)
  const method = options.method ?? 'GET'
  if (method === 'GET') {
    for (const [key, value] of Object.entries(input)) {
      if (value !== undefined) {
        url.searchParams.set(key, String(value))
      }
    }
  }
  const headers = new Headers(options.headers)
  headers.set('x-atmail-client', options.source ?? 'runner')
  if (method === 'POST' && !options.bodyless) {
    headers.set('content-type', 'application/json')
  }
  const response = await fetch(url, {
    method,
    headers,
    signal: options.signal ?? AbortSignal.timeout(15_000),
    body:
      method === 'POST' && !options.bodyless
        ? JSON.stringify(input)
        : undefined,
  })
  if (!response.ok) {
    throw new RpcError(
      response.status,
      await readJson(response),
      Number(response.headers.get('retry-after') ?? 0),
    )
  }
  const text = new TextDecoder().decode(
    await readBounded(response, 8 * 1024 * 1024),
  )
  return (text ? JSON.parse(text) : {}) as T
}

export async function control<T = unknown>(
  path: string,
  body?: unknown,
): Promise<T> {
  const response = await fetch('http://gateway:8080/' + path, {
    method: body === undefined ? 'GET' : 'POST',
    headers: { 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(10_000),
  })
  assert(response.ok, await response.clone().text())
  return readJson(response) as Promise<T>
}

interface DidDocument {
  id: string
  verificationMethod: {
    id: string
    type: string
    controller: string
    publicKeyMultibase: string
  }[]
  service: { id: string; type: string; serviceEndpoint: string }[]
}

async function resolveDid(did: string): Promise<DidDocument> {
  assert(/^did:web:account-[0-9]+\.identity\.test$/.test(did))
  const response = await fetch(
    'https://' + did.slice('did:web:'.length) + '/.well-known/did.json',
  )
  assert(response.ok)
  const document = (await readJson(response)) as DidDocument
  assert.equal(document.id, did)
  return document
}

function document(
  did: string,
  handle: string,
  endpoint: string,
  keys: Record<string, string>,
) {
  return {
    '@context': [
      'https://www.w3.org/ns/did/v1',
      'https://w3id.org/security/multikey/v1',
    ],
    id: did,
    alsoKnownAs: ['at://' + handle],
    verificationMethod: Object.entries(keys).map(([name, key]) => ({
      id: did + '#' + name,
      type: 'Multikey',
      controller: did,
      publicKeyMultibase: key.replace('did:key:', ''),
    })),
    service: [
      {
        id: did + '#atproto_pds',
        type: 'AtprotoPersonalDataServer',
        serviceEndpoint: endpoint,
      },
    ],
  }
}

export type PdsName = 'pds-a' | 'pds-b' | 'pds-c'

export class Actor {
  did: DidString
  pds: PdsName
  endpoint: string
  password: string
  accessJwt: string
  source: string

  constructor(data: {
    did: DidString
    pds: PdsName
    password: string
    accessJwt: string
    source: string
  }) {
    this.did = data.did
    this.pds = data.pds
    this.endpoint = 'https://' + data.pds + '.test'
    this.password = data.password
    this.accessJwt = data.accessJwt
    this.source = data.source
  }

  call<T>(
    lxm: string,
    input: Record<string, unknown> = {},
    method: 'GET' | 'POST' = 'GET',
  ) {
    return rpc<T>(this.endpoint, lxm, input, {
      method,
      source: this.source,
      headers: { authorization: 'Bearer ' + this.accessJwt },
    })
  }

  async device(source: string) {
    const session = await rpc<{ accessJwt: string }>(
      this.endpoint,
      'com.atproto.server.createSession',
      {
        identifier: this.did,
        password: this.password,
      },
      { method: 'POST', source },
    )
    return new Actor({ ...this, accessJwt: session.accessJwt, source })
  }

  async createSpace(type: 'mailbox' | 'store', skey = 'self') {
    const result = await this.call<{ space: SpaceRefString }>(
      'com.atproto.space.createSpace',
      {
        spaceType: 'network.atmail.' + type,
        skey,
        policy:
          type === 'mailbox'
            ? { $type: 'com.atproto.memberspace.policy', publicWrite: true }
            : { $type: 'com.atproto.personalspace.policy' },
      },
      'POST',
    )
    return result.space
  }

  async authorize(
    space: SpaceRefString,
    notify?: string,
    options: { exportable?: boolean } = {},
  ) {
    // An exportable key lets the Go reader sign with the same credential.
    const key = await P256Keypair.create({
      exportable: options.exportable ?? false,
    })
    const delegation = await this.call<{ token: string }>(
      'com.atproto.space.getDelegationToken',
      { space },
    )
    const authority = SpaceRef.parse(space).spaceDid
    const doc = await resolveDid(authority)
    const endpoint = doc.service.find((service) =>
      service.id.endsWith('#atproto_pds'),
    )!.serviceEndpoint
    const token = randomUUID()
    if (notify) {
      await control('register', { target: notify, space, token })
    }
    const result = await rpc<{ credential: string }>(
      endpoint,
      'com.atproto.space.authorizeSpaceSync',
      {
        space,
        credentialKey: key.did(),
        delegationToken: delegation.token,
        ...(notify ? { notify: { endpoint: 'https://' + notify, token } } : {}),
      },
      { method: 'POST', source: this.source },
    )
    return new Credential(
      space,
      endpoint,
      result.credential,
      key,
      this.source,
      token,
    )
  }
}

let identitySlot = 0

export async function createActor(
  pds: PdsName,
  source = 'client-a',
  options: { did?: DidString } = {},
) {
  const name = 'u' + randomUUID().replaceAll('-', '').slice(0, 12)
  assert(
    options.did || identitySlot < 256,
    'Temporary identity slots exhausted',
  )
  const did =
    options.did ??
    (('did:web:account-' + identitySlot++ + '.identity.test') as DidString)
  const handle = name + '.' + pds + '.test'
  const endpoint = 'https://' + pds + '.test'
  const password = randomUUID() + randomUUID()
  const initialKey = await Secp256k1Keypair.create()
  await control('document', {
    did,
    document: document(did, handle, endpoint, { atproto: initialKey.did() }),
  })
  const token = await createServiceJwt({
    iss: did,
    aud: 'did:web:' + pds + '.test',
    lxm: 'com.atproto.server.createAccount',
    keypair: initialKey,
  })
  const session = await rpc<{ accessJwt: string; did: string }>(
    endpoint,
    'com.atproto.server.createAccount',
    {
      did,
      handle,
      email: name + '@example.com',
      password,
    },
    { method: 'POST', source, headers: { authorization: 'Bearer ' + token } },
  )
  assert.equal(session.did, did)
  const actor = new Actor({
    did,
    pds,
    password,
    accessJwt: session.accessJwt,
    source,
  })
  const recommended = await actor.call<{
    verificationMethods: Record<string, string>
  }>('com.atproto.identity.getRecommendedDidCredentials')
  assert(
    recommended.verificationMethods.atproto_kem,
    'Spaces needs a published KEM key',
  )
  await control('document', {
    did,
    document: document(did, handle, endpoint, recommended.verificationMethods),
  })
  await rpc(
    endpoint,
    'com.atproto.server.activateAccount',
    {},
    {
      method: 'POST',
      bodyless: true,
      source,
      headers: { authorization: 'Bearer ' + actor.accessJwt },
    },
  )
  return actor.device(source)
}

export interface Writer {
  $type: string
  repo: DidString
  repoRev?: string
  spaceRev: string
}

export class Credential {
  space: SpaceRefString
  endpoint: string
  token: string
  key: P256Keypair
  source: string
  notificationToken: string
  timeoutMs = 15_000

  constructor(
    space: SpaceRefString,
    endpoint: string,
    token: string,
    key: P256Keypair,
    source: string,
    notificationToken: string,
  ) {
    this.space = space
    this.endpoint = endpoint
    this.token = token
    this.key = key
    this.source = source
    this.notificationToken = notificationToken
  }

  async request(
    lxm: string,
    repo?: DidString,
    params: Record<string, unknown> = {},
  ) {
    const audience = repo ?? SpaceRef.parse(this.space).spaceDid
    const doc = await resolveDid(audience)
    const endpoint = doc.service.find((service) =>
      service.id.endsWith('#atproto_pds'),
    )!.serviceEndpoint
    const { headers } = await createSpaceSigHeaders({
      authorization: 'Atproto-Space-Credential ' + this.token,
      audience,
      keypair: this.key,
    })
    const requestHeaders = new Headers(headers)
    requestHeaders.set('x-atmail-client', this.source)
    requestHeaders.set('accept-encoding', 'identity')
    const profile = lxm.endsWith('.getRecord')
      ? RECORD_MAC_PROFILE
      : COMMIT_MAC_PROFILE
    let mac
    if (repo && !lxm.endsWith('.getBlob')) {
      const key = doc.verificationMethod.find((key) =>
        key.id.endsWith('#atproto_kem'),
      )!
      mac = await encapsulate(
        ('did:key:' + key.publicKeyMultibase) as DidString,
      )
      requestHeaders.set(
        'accept-signature',
        formatMacRequest(profile, mac.keyShare),
      )
    }
    const url = new URL('/xrpc/' + lxm, endpoint)
    for (const [key, value] of Object.entries({
      space: this.space,
      repo,
      ...params,
    })) {
      if (value !== undefined) {
        url.searchParams.set(key, String(value))
      }
    }
    const response = await fetch(url, {
      headers: requestHeaders,
      signal: AbortSignal.timeout(this.timeoutMs),
    })
    if (!response.ok) {
      throw new RpcError(
        response.status,
        await readJson(response),
        Number(response.headers.get('retry-after') ?? 0),
      )
    }
    return {
      response,
      mac: mac ? { ...mac, headers: response.headers } : undefined,
    }
  }

  async writers() {
    const writers: Writer[] = []
    let cursor: string | undefined
    do {
      assert(writers.length < 1000, 'writer pagination loop')
      const { response } = await this.request(
        'com.atproto.space.listWriters',
        undefined,
        { limit: 1, cursor },
      )
      const page = (await readJson(response)) as {
        repos: Writer[]
        cursor?: string
      }
      writers.push(...page.repos)
      assert(!page.cursor || page.cursor !== cursor, 'stuck writer cursor')
      cursor = page.cursor
    } while (cursor)
    return writers
  }

  async snapshot(repo: DidString) {
    const { response, mac } = await this.request(
      'com.atproto.space.getRepo',
      repo,
    )
    assert(mac)
    return verifyRepoStarFull([await readBounded(response, 32 * 1024 * 1024)], {
      space: this.space,
      repo,
      ...mac,
    })
  }

  async record(
    repo: DidString,
    rkey: string,
    collection = 'network.atmail.delivery',
  ) {
    const { response, mac } = await this.request(
      'com.atproto.space.getRecord',
      repo,
      { collection, rkey },
    )
    assert(mac)
    const wire = (await readJson(response)) as JsonValue
    const value = jsonToLex(wire) as {
      uri: string
      cid: string
      value: Record<string, never>
    }
    await verifyRecord(value, {
      ...mac,
      uri: `${this.space}/${repo}/${collection}/${rkey}` as SpaceAtUriString,
    })
    return wire as unknown as { uri: string; cid: string; value: unknown }
  }

  async delta(
    repo: DidString,
    baseline: { commit: SpaceCommit; records: VerifiedRecord[] },
    afterPage?: (pageNumber: number) => Promise<void>,
  ) {
    const accumulator = new RepoCommit()
    for (const record of baseline.records) {
      accumulator.add(record.collection, record.rkey, record.cid)
    }
    const operations = []
    let cursor: string | undefined
    let commit: SpaceCommit
    let pageNumber = 0
    do {
      assert(operations.length < 1000, 'operation pagination loop')
      const { response, mac } = await this.request(
        'com.atproto.space.listRepoOps',
        repo,
        { since: baseline.commit.rev, limit: 1, cursor },
      )
      assert(mac)
      const page = jsonToLex(
        (await readJson(response)) as JsonValue,
      ) as unknown as {
        commit: SpaceCommit
        cursor?: string
        ops: {
          collection: NsidString
          rkey: RecordKeyString
          cid: string | null
          prev: string | null
        }[]
      }
      verifyCommit(page.commit, { space: this.space, repo, ...mac })
      accumulator.applyOps(
        page.ops.map((op) => ({
          ...op,
          cid: op.cid ? parseCid(op.cid) : null,
          prev: op.prev ? parseCid(op.prev) : null,
        })),
      )
      operations.push(...page.ops)
      assert(!page.cursor || page.cursor !== cursor, 'stuck operation cursor')
      cursor = page.cursor
      commit = page.commit
      await afterPage?.(++pageNumber)
    } while (cursor)
    assert(
      accumulator.matches(commit!),
      'incremental digest mismatch: full snapshot recovery required',
    )
    return { operations, commit: commit! }
  }
}

export async function prepare(
  sender: Actor,
  recipient: Actor,
  mailbox: SpaceRefString,
  text = 'Hello',
  attachment = false,
) {
  const draft = await createDraft({
    to: [recipient.did],
    text,
    attachments: attachment
      ? [
          {
            name: 'hello.txt',
            mimeType: 'text/plain',
            bytes: new TextEncoder().encode('independent attachment'),
          },
        ]
      : [],
  })
  const message = await finalizeDraft(draft, sender.did)
  const plan = await prepareSend(message, [
    { did: recipient.did, mailbox, version: 1, limits: { ...ceilings } },
  ])
  return { delivery: plan.deliveries[0], blobs: draft.blobs }
}

async function uploadBlob(actor: Actor, attachment: AttachmentData) {
  const { bytes, blob } = attachment
  const response = await fetch(
    actor.endpoint + '/xrpc/com.atproto.repo.uploadBlob',
    {
      method: 'POST',
      headers: {
        authorization: 'Bearer ' + actor.accessJwt,
        'content-type': blob.mimeType,
        'x-atmail-client': actor.source,
      },
      signal: AbortSignal.timeout(15_000),
      body: bytes as BodyInit,
    },
  )
  if (!response.ok) {
    throw new RpcError(
      response.status,
      await readJson(response),
      Number(response.headers.get('retry-after') ?? 0),
    )
  }
  const uploaded = (await readJson(response)) as { blob: unknown }
  assert.deepEqual(uploaded.blob, blob)
}

export async function publish(
  sender: Actor,
  delivery: PreparedDelivery,
  blobs: AttachmentData[] = [],
) {
  for (const attachment of blobs) {
    await uploadBlob(sender, attachment)
  }
  const result = await sender.call<{ uri: string; cid: string }>(
    'com.atproto.space.createRecord',
    {
      space: delivery.recipient.mailbox,
      repo: sender.did,
      collection: 'network.atmail.delivery',
      rkey: delivery.recordKey,
      record: delivery.value,
      validate: false,
    },
    'POST',
  )
  assert.equal(result.uri, delivery.uri)
  assert.equal(result.cid, delivery.cid)
  return result
}

export async function retainRawOnce(
  recipient: Actor,
  credential: Credential,
  sender: Actor,
  delivery: PreparedDelivery,
  store: SpaceRefString,
) {
  const fetched = await credential.record(sender.did, delivery.recordKey)
  const pair = await inspectDelivery(fetched, {
    ownerDid: recipient.did,
    mailbox: credential.space,
  })
  for (const blob of (pair.mail.envelope as Envelope).attachments) {
    const { response } = await credential.request(
      'com.atproto.space.getBlob',
      sender.did,
      { cid: blob.ref.$link },
    )
    const bytes = await readBounded(response, blob.size)
    await validateBlob(blob, bytes)
    await uploadBlob(recipient, { blob, bytes })
  }
  // This tests first retention only. Shared-state CAS/suppression is not emulated.
  await recipient.call(
    'com.atproto.space.applyWrites',
    {
      space: store,
      repo: recipient.did,
      validate: false,
      writes: [pair.mail, pair.state].map((value) => ({
        $type: 'com.atproto.space.applyWrites#create',
        collection: value.$type,
        rkey: pair.recordKey,
        value,
      })),
    },
    'POST',
  )
  const retained = await recipient.call<{ value: unknown; cid: string }>(
    'com.atproto.space.getRecord',
    {
      space: store,
      repo: recipient.did,
      collection: 'network.atmail.mail',
      rkey: pair.recordKey,
    },
  )
  assert.equal(retained.cid, await recordCid(pair.mail))
  assert.deepEqual(retained.value, pair.mail)
  return pair
}

export const toJson = (record: VerifiedRecord) => lexToJson(record.record)

/** Exercise SDK receive orchestration with the real network adapter. */
export async function retainOnce(
  recipient: Actor,
  credential: Credential,
  _sender: Actor,
  delivery: PreparedDelivery,
  store: SpaceRefString,
) {
  const { client } = sdkFor(recipient, credential.space, store, {
    timeoutMs: credential.timeoutMs,
  })
  const result = await client.receive(delivery.uri)
  assert(result.status !== 'alreadyDeleted')
  return {
    recordKey: result.mail.recordKey,
    mail: result.mail.mail,
    state: result.mail.state,
  }
}
