import { DidResolver } from '@atproto/identity'
import type { AtprotoSession } from '../../session.js'
import { P256Keypair } from '@atproto/crypto'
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
import type {
  DidString,
  SpaceRefString,
  SpaceAtUriString,
  NsidString,
  RecordKeyString,
} from '@atproto/syntax'
import {
  AtmailError,
  parseSpaceAddress,
  RepoHistoryUnavailableError,
  type MailboxRecord,
  type SyncRequest,
} from '../protocol.js'
import { readBounded, readJson } from './body.js'

export interface DidDocument {
  id: string
  alsoKnownAs?: string[]
  verificationMethod: {
    id: string
    type: string
    controller: string
    publicKeyMultibase: string
  }[]
  service: { id: string; type: string; serviceEndpoint: string }[]
}

export interface SpacesOptions {
  did: string
  store: string
  session: AtprotoSession
  /** Internal transport override for the network fixture, not a client option. */
  fetch?: typeof fetch
  timeoutMs?: number
  pageSize?: number
  maxSnapshotBytes?: number
}

export class RpcError extends Error {
  readonly status: number
  readonly error: string
  readonly retryAfterSeconds: number

  constructor(status: number, body: unknown, retryAfterSeconds = 0) {
    const fields =
      body && typeof body === 'object'
        ? (body as { error?: string; message?: string })
        : {}
    super(`${status} ${fields.error ?? 'Unknown'}: ${fields.message ?? ''}`)
    this.status = status
    this.error = fields.error ?? 'Unknown'
    this.retryAfterSeconds = retryAfterSeconds
  }
}

interface Grant {
  token: string
  key: P256Keypair
  expires: number
}
interface Mirror {
  commit: SpaceCommit
  records: VerifiedRecord[]
}

/** HTTP, credential binding, MAC verification and repository continuity. No mail policy. */
export class SpacesNetwork {
  readonly options: SpacesOptions
  readonly mirrors = new Map<string, Mirror>()
  #grants = new Map<string, Promise<Grant>>()

  constructor(options: SpacesOptions) {
    this.options = options
    const store = parseSpaceAddress(options.store)

    if (
      store?.authority !== options.did ||
      store.type !== 'network.atmail.store'
    ) {
      throw new AtmailError('InvalidStore')
    }
  }

  async document(did: string, options: SyncRequest = {}) {
    options.signal?.throwIfAborted()
    const resolver = new DidResolver({
      timeout: this.options.timeoutMs ?? 15_000,
      fetch: async (input, init) => {
        const signals = [init?.signal, options.signal].filter(
          (signal): signal is AbortSignal => !!signal,
        )
        const response = await this.response(new URL(String(input)), {
          ...init,
          signal: signals.length ? AbortSignal.any(signals) : undefined,
        })

        // Apply the same body bound to DID documents as other JSON reads.
        return new Response(JSON.stringify(await readJson(response)), {
          headers: { 'content-type': 'application/json' },
        })
      },
    })
    const document = await resolver.resolve(did)

    if (
      !document ||
      document.id !== did ||
      !Array.isArray(document.service) ||
      !Array.isArray(document.verificationMethod)
    ) {
      throw new AtmailError('InvalidDidDocument')
    }

    options.signal?.throwIfAborted()

    return document as DidDocument
  }

  async endpoint(did: string, options: SyncRequest = {}) {
    return pdsEndpoint(await this.document(did, options))
  }

  async response(url: URL | string, init: RequestInit = {}, own = false) {
    const timeout = AbortSignal.timeout(this.options.timeoutMs ?? 15_000)
    const signal = init.signal
      ? AbortSignal.any([init.signal, timeout])
      : timeout

    if (this.options.session.did !== this.options.did) {
      throw new AtmailError(
        'SessionChanged',
        'The session account changed. Construct a new AtmailClient.',
      )
    }

    const request = { ...init, signal, redirect: 'error' as const }
    let response: Response

    if (own) {
      // Never give the session an absolute recipient/authority URL. Its handler
      // owns PDS routing, token refresh and OAuth DPoP authentication.
      if (typeof url !== 'string' || !url.startsWith('/xrpc/')) {
        throw new AtmailError('InvalidSessionRequest')
      }

      response = await this.options.session.fetchHandler(url, request)
    } else {
      if (!(url instanceof URL)) {
        throw new AtmailError('InvalidRequestUrl')
      }

      response = await (this.options.fetch ?? fetch)(url, request)
    }

    if (!response.ok) {
      const retry = response.headers.get('retry-after')
      const seconds =
        retry && /^\d+$/.test(retry)
          ? Number(retry)
          : Math.max(0, (Date.parse(retry ?? '') - Date.now()) / 1000) || 0
      throw new RpcError(response.status, await readJson(response), seconds)
    }

    return response
  }

  async rpc<T>(
    endpoint: string | undefined,
    method: string,
    input: Record<string, unknown> = {},
    options: SyncRequest & { post?: boolean; own?: boolean } = {},
  ): Promise<T> {
    const query = new URLSearchParams()

    if (!options.post) {
      for (const [key, value] of Object.entries(input)) {
        if (value !== undefined) {
          query.set(key, String(value))
        }
      }
    }

    const path = '/xrpc/' + method + (query.size ? '?' + query.toString() : '')
    const url = endpoint === undefined ? path : new URL(path, endpoint)

    const response = await this.response(
      url,
      {
        method: options.post ? 'POST' : 'GET',
        headers: options.post
          ? { 'content-type': 'application/json' }
          : undefined,
        body: options.post ? JSON.stringify(input) : undefined,
        signal: options.signal,
      },
      options.own,
    )
    const text = new TextDecoder().decode(
      await readBounded(response, 8 * 1024 * 1024),
    )

    return (text ? JSON.parse(text) : {}) as T
  }

  async own<T>(
    method: string,
    input: Record<string, unknown>,
    options: SyncRequest & { post?: boolean } = {},
  ) {
    return this.rpc<T>(undefined, method, input, { ...options, own: true })
  }

  async grant(space: string, options: SyncRequest) {
    let pending = this.#grants.get(space)

    if (pending && (await pending).expires > Date.now() + 10_000) {
      return pending
    }

    pending = this.authorize(space, options)
    this.#grants.set(space, pending)

    try {
      return await pending
    } catch (error) {
      if (this.#grants.get(space) === pending) {
        this.#grants.delete(space)
      }

      throw error
    }
  }

  private async authorize(space: string, options: SyncRequest): Promise<Grant> {
    const address = parseSpaceAddress(space)

    if (!address) {
      throw new AtmailError('InvalidSpaceRef')
    }

    const key = await P256Keypair.create()
    const delegated = await this.own<{ token: string }>(
      'com.atproto.space.getDelegationToken',
      { space },
      options,
    )
    const result = await this.rpc<{ credential: string }>(
      await this.endpoint(address.authority, options),
      'com.atproto.space.authorizeSpaceSync',
      { space, credentialKey: key.did(), delegationToken: delegated.token },
      { ...options, post: true },
    )
    // This unverified claim only schedules renewal. Servers verify the credential;
    // records and commits are separately authenticated below.
    const payload = JSON.parse(
      atob(
        result.credential
          .split('.')[1]
          .replaceAll('-', '+')
          .replaceAll('_', '/'),
      ),
    )

    if (!Number.isSafeInteger(payload.exp)) {
      throw new AtmailError('InvalidCredential')
    }

    return { key, token: result.credential, expires: payload.exp * 1000 }
  }

  async read(
    space: string,
    method: string,
    repo?: string,
    params: Record<string, unknown> = {},
    options: SyncRequest = {},
  ) {
    const address = parseSpaceAddress(space)

    if (!address) {
      throw new AtmailError('InvalidSpaceRef')
    }

    const audience = repo ?? address.authority
    const document = await this.document(audience, options)
    const grant = await this.grant(space, options)
    const signed = await createSpaceSigHeaders({
      authorization: 'Atproto-Space-Credential ' + grant.token,
      audience: audience as DidString,
      keypair: grant.key,
    })
    const headers = new Headers(signed.headers)
    let mac

    if (repo && !method.endsWith('.getBlob')) {
      const key = document.verificationMethod.find(
        (key) =>
          key.id === audience + '#atproto_kem' && key.controller === audience,
      )

      if (!key) {
        throw new AtmailError('MissingKemKey')
      }

      mac = await encapsulate(
        ('did:key:' + key.publicKeyMultibase) as DidString,
      )
      headers.set(
        'accept-signature',
        formatMacRequest(
          method.endsWith('.getRecord')
            ? RECORD_MAC_PROFILE
            : COMMIT_MAC_PROFILE,
          mac.keyShare,
        ),
      )
    }

    const url = new URL('/xrpc/' + method, pdsEndpoint(document))

    for (const [key, value] of Object.entries({ space, repo, ...params })) {
      if (value !== undefined) {
        url.searchParams.set(key, String(value))
      }
    }

    let response

    try {
      response = await this.response(url, { headers, signal: options.signal })
    } catch (error) {
      if (
        error instanceof RpcError &&
        ['JwtExpired', 'CredentialRevoked'].includes(error.error)
      ) {
        this.#grants.delete(space)
      }

      throw error
    }

    return {
      response,
      mac: mac ? { ...mac, headers: response.headers } : undefined,
    }
  }

  async record(
    space: string,
    repo: string,
    collection: string,
    rkey: string,
    options: SyncRequest = {},
  ) {
    const { response, mac } = await this.read(
      space,
      'com.atproto.space.getRecord',
      repo,
      { collection, rkey },
      options,
    )

    if (!mac) {
      throw new AtmailError('MissingAuthentication')
    }

    const wire = (await readJson(response)) as JsonValue
    const value = jsonToLex(wire) as {
      uri: string
      cid: string
      value: Record<string, never>
    }
    const uri = `${space}/${repo}/${collection}/${rkey}`

    if (value.uri !== uri) {
      throw new AtmailError('RecordUriMismatch')
    }

    await verifyRecord(value, { ...mac, uri: uri as SpaceAtUriString })

    return wire as unknown as { uri: string; cid: string; value: unknown }
  }

  async snapshot(space: string, repo: string, options: SyncRequest = {}) {
    const { response, mac } = await this.read(
      space,
      'com.atproto.space.getRepo',
      repo,
      {},
      options,
    )

    if (!mac) {
      throw new AtmailError('MissingAuthentication')
    }

    const snapshot = await verifyRepoStarFull(
      [
        await readBounded(
          response,
          this.options.maxSnapshotBytes ?? 32 * 1024 * 1024,
        ),
      ],
      { space: space as SpaceRefString, repo: repo as DidString, ...mac },
    )
    this.mirrors.set(space + '/' + repo, snapshot)

    return snapshot
  }

  async delta(
    space: string,
    repo: string,
    since: string,
    options: SyncRequest = {},
  ) {
    const baseline = this.mirrors.get(space + '/' + repo)

    if (!baseline || baseline.commit.rev !== since) {
      throw new RepoHistoryUnavailableError()
    }

    const accumulator = new RepoCommit()

    for (const record of baseline.records) {
      accumulator.add(record.collection, record.rkey, record.cid)
    }

    const operations: {
      collection: string
      rkey: string
      cid: string | null
    }[] = []
    const seen = new Set<string>()
    let cursor: string | undefined
    let commit: SpaceCommit
    do {
      if (seen.size >= 1000) {
        throw new AtmailError('PaginationLimit')
      }

      const { response, mac } = await this.read(
        space,
        'com.atproto.space.listRepoOps',
        repo,
        { since, cursor, limit: this.options.pageSize ?? 100 },
        options,
      )

      if (!mac) {
        throw new AtmailError('MissingAuthentication')
      }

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
      verifyCommit(page.commit, {
        space: space as SpaceRefString,
        repo: repo as DidString,
        ...mac,
      })

      try {
        accumulator.applyOps(
          page.ops.map((op) => ({
            ...op,
            cid: op.cid ? parseCid(op.cid, { flavor: 'cbor' }) : null,
            prev: op.prev ? parseCid(op.prev, { flavor: 'cbor' }) : null,
          })),
        )
      } catch {
        throw new RepoHistoryUnavailableError()
      }

      operations.push(
        ...page.ops.map(({ collection, rkey, cid }) => ({
          collection,
          rkey,
          cid,
        })),
      )

      if (
        operations.length > 100_000 ||
        (page.cursor && seen.has(page.cursor))
      ) {
        throw new AtmailError('PaginationLimit')
      }

      cursor = page.cursor

      if (cursor) {
        seen.add(cursor)
      }

      commit = page.commit
    } while (cursor)

    if (!accumulator.matches(commit!)) {
      throw new RepoHistoryUnavailableError()
    }

    // Keep a digest-only mirror. Operation values are fetched and authenticated
    // by getDelivery; no unverified page escapes before the final digest matches.
    const records = new Map(
      baseline.records.map((r) => [r.collection + '/' + r.rkey, r]),
    )

    for (const op of operations) {
      const key = op.collection + '/' + op.rkey

      if (op.cid === null) {
        records.delete(key)
      } else {
        records.set(key, {
          collection: op.collection as NsidString,
          rkey: op.rkey as RecordKeyString,
          cid: parseCid(op.cid, { flavor: 'cbor' }),
          record: {},
        })
      }
    }

    this.mirrors.set(space + '/' + repo, {
      commit: commit!,
      records: [...records.values()],
    })

    return { space, repo, revision: commit!.rev, operations }
  }
}

export function pdsEndpoint(document: DidDocument) {
  const service = document.service.find(
    (service) =>
      service.id === document.id + '#atproto_pds' &&
      service.type === 'AtprotoPersonalDataServer',
  )

  if (!service || new URL(service.serviceEndpoint).protocol !== 'https:') {
    throw new AtmailError('InvalidPdsEndpoint')
  }

  return service.serviceEndpoint
}

export function mailboxRecords(records: VerifiedRecord[]): MailboxRecord[] {
  return records.map((record) => ({
    collection: record.collection,
    rkey: record.rkey,
    cid: record.cid.toString(),
    value: lexToJson(record.record),
  }))
}
