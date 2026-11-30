import {
  AtmailError,
  WriteConflictError,
  DeliveryNotFoundError,
  MailboxRepoNotFoundError,
  RepoHistoryUnavailableError,
  parseSpaceAddress,
  recordCid,
  mailRecordKey,
  validateBlob,
  validateAtmail,
  isInDefaultView,
  type AtmailAdapter,
  type AttachmentData,
  type BlobRef,
  type BlobSource,
  type EditableCollection,
  type Envelope,
  type Mail,
  type MailboxSource,
  type MailQuery,
  type MailSnapshot,
  type PairSnapshot,
  type PreparedDelivery,
  type Publication,
  type RecordListQuery,
  type RecordTypes,
  type Snapshot,
  type State,
  type Store,
  type StorePlan,
  type SyncRequest,
  type MailboxRecord,
} from '../protocol.js'
import {
  SpacesNetwork,
  RpcError,
  mailboxRecords,
  type SpacesOptions,
} from './network.js'
import { readBounded, readJson } from './body.js'
import { compareInstants, compareStrings, paginate } from './listing.js'

const RETENTION = 'network.atmail.adapter.retention'
const ATTEMPT = 'network.atmail.adapter.publicationAttempt'
const CONFIRMATION = 'network.atmail.adapter.publication'

export class SpacesCasUnavailableError extends AtmailError {
  constructor() {
    super(
      'SpacesCasUnavailable',
      'This Spaces revision lacks atomic record-CID conditions. Updates, deletion and self-mail merges are unavailable.',
    )
  }
}

/** A real network adapter for the pinned Spaces API. Conditional writes fail closed. */
export class SpacesAdapter implements AtmailAdapter {
  readonly network: SpacesNetwork
  readonly mailboxSync: MailboxSource
  readonly capabilities = Object.freeze({
    recordCidCas: false,
    createOnlyBatches: true,
    portableRetentionMarkers: true,
    deletion: false,
    mailboxSync: true,
    listing: true,
  })
  #publishing = new Set<string>()

  constructor(options: SpacesOptions) {
    this.network = new SpacesNetwork(options)
    this.mailboxSync = {
      listWriters: async (space, request) => {
        const { response } = await this.network.read(
          space,
          'com.atproto.space.listWriters',
          undefined,
          { cursor: request.cursor, limit: options.pageSize ?? 100 },
          request,
        )
        const page = (await readJson(response)) as {
          repos: {
            $type: string
            repo: string
            repoRev?: string
            spaceRev: string
          }[]
          cursor?: string
        }

        return {
          writers: page.repos.map((writer) =>
            writer.$type === 'com.atproto.space.defs#repoRemoved'
              ? {
                  repo: writer.repo,
                  spaceRev: writer.spaceRev,
                  removed: true as const,
                }
              : {
                  repo: writer.repo,
                  spaceRev: writer.spaceRev,
                  repoRev: writer.repoRev!,
                },
          ),
          cursor: page.cursor,
        }
      },
      getRepo: async (space, repo, request) => {
        try {
          const snapshot = await this.network.snapshot(space, repo, request)

          return {
            space,
            repo,
            revision: snapshot.commit.rev,
            records: mailboxRecords(snapshot.records),
          }
        } catch (error) {
          if (missingRepo(error)) {
            throw new MailboxRepoNotFoundError()
          }

          throw error
        }
      },
      listRepoOps: async (space, repo, request) => {
        if (request.cursor) {
          throw new RepoHistoryUnavailableError()
        }

        try {
          return await this.network.delta(space, repo, request.since, request)
        } catch (error) {
          if (missingRepo(error)) {
            throw new MailboxRepoNotFoundError()
          }

          throw error
        }
      },
    }
  }

  async resolveHandle(handle: string) {
    const { did } = await this.network.own<{ did: string }>(
      'com.atproto.identity.resolveHandle',
      { handle },
    )
    const document = await this.network.document(did)

    if (!document.alsoKnownAs?.includes('at://' + handle)) {
      throw new AtmailError('HandleMismatch')
    }

    return did
  }

  async getDeclaration(did: string) {
    try {
      const record = await this.network.rpc<{
        uri: string
        cid: string
        value: unknown
      }>(await this.network.endpoint(did), 'com.atproto.repo.getRecord', {
        repo: did,
        collection: 'network.atmail.declaration',
        rkey: 'self',
      })

      if (
        record.uri !== `at://${did}/network.atmail.declaration/self` ||
        (await recordCid(record.value)) !== record.cid
      ) {
        throw new AtmailError('DeclarationMismatch')
      }

      return record.value
    } catch (error) {
      if (error instanceof RpcError && error.error === 'RecordNotFound') {
        return null
      }

      throw error
    }
  }

  async getDelivery(uri: string, options: SyncRequest = {}) {
    const ref = parseSpaceAddress(uri, true)

    if (
      !ref ||
      ref.collection !== 'network.atmail.delivery' ||
      ref.type !== 'network.atmail.mailbox'
    ) {
      throw new AtmailError('InvalidDeliveryUri')
    }

    const space = `at:space/${ref.authority}/${ref.type}/${ref.key}`

    try {
      return await this.network.record(
        space,
        ref.writer!,
        ref.collection,
        ref.rkey!,
        options,
      )
    } catch (error) {
      if (
        error instanceof RpcError &&
        ['RecordNotFound', 'RepoNotFound'].includes(error.error)
      ) {
        throw new DeliveryNotFoundError()
      }

      throw error
    }
  }

  async readBlob(blob: BlobRef, source: BlobSource) {
    const { response } = await this.network.read(
      source.space,
      'com.atproto.space.getBlob',
      source.writer,
      { cid: blob.ref.$link },
      source,
    )
    const bytes = await readBounded(
      response,
      Math.min(source.maxBytes, blob.size),
    )
    await validateBlob(blob, bytes)

    return bytes
  }

  private async upload(blobs: AttachmentData[], options: SyncRequest = {}) {
    for (const { blob, bytes } of blobs) {
      await validateBlob(blob, bytes)
      const response = await this.network.response(
        '/xrpc/com.atproto.repo.uploadBlob',
        {
          method: 'POST',
          headers: { 'content-type': blob.mimeType },
          body: bytes as BodyInit,
          signal: options.signal,
        },
        true,
      )
      const result = (await readJson(response)) as { blob: unknown }

      if ((await recordCid(result.blob)) !== (await recordCid(blob))) {
        throw new AtmailError('BlobReferenceMismatch')
      }
    }
  }

  private assertStore(store: Store) {
    if (
      store.ownerDid !== this.network.options.did ||
      store.space !== this.network.options.store
    ) {
      throw new AtmailError('StoreMismatch')
    }
  }

  private async storeRows(store: Store, options: SyncRequest = {}) {
    this.assertStore(store)

    try {
      return mailboxRecords(
        (await this.network.snapshot(store.space, store.ownerDid, options))
          .records,
      )
    } catch (error) {
      if (missingRepo(error)) {
        return []
      }

      throw error
    }
  }

  private mailFromRows(rows: MailboxRecord[], recordKey: string): MailSnapshot {
    const find = (collection: string) =>
      rows.find((r) => r.collection === collection && r.rkey === recordKey)
    const marker = find(RETENTION)?.value as
      | { version?: number; status?: string }
      | undefined

    if (
      marker &&
      (marker.version !== 1 ||
        !['retained', 'deleted'].includes(marker.status ?? ''))
    ) {
      throw new AtmailError('InvalidRetentionMarker')
    }

    if (marker?.status === 'deleted') {
      return { kind: 'deleted' }
    }

    const mail = find('network.atmail.mail')
    const state = find('network.atmail.state')

    if (!mail && !state && !marker) {
      return { kind: 'absent' }
    }

    if (!mail || !state) {
      throw new AtmailError('InconsistentStore')
    }

    return {
      kind: 'present',
      pair: {
        mail: { recordKey, cid: mail.cid, value: mail.value as Mail },
        state: { recordKey, cid: state.cid, value: state.value as State },
      },
    }
  }

  async getMail(store: Store, recordKey: string, options: SyncRequest = {}) {
    return this.mailFromRows(await this.storeRows(store, options), recordKey)
  }

  async listMail(store: Store, query: MailQuery) {
    const rows = await this.storeRows(store, query)
    const pairs: PairSnapshot[] = []
    const keys = new Set(
      rows
        .filter((r) =>
          ['network.atmail.mail', 'network.atmail.state', RETENTION].includes(
            r.collection,
          ),
        )
        .map((r) => r.rkey),
    )

    for (const key of keys) {
      const snapshot = this.mailFromRows(rows, key)

      if (snapshot.kind === 'present') {
        const pair = snapshot.pair

        if (
          (query.view === 'all' ||
            isInDefaultView(pair.state.value, query.view)) &&
          query.labels.every((label) => pair.state.value.labels.includes(label))
        ) {
          pairs.push(pair)
        }
      }
    }

    return paginate(
      pairs,
      query,
      [store, query.view, query.labels],
      (pair) => [
        query.view === 'inbox'
          ? (pair.mail.value.received?.receivedAt ?? pair.mail.value.storedAt)
          : query.view === 'outbox'
            ? pair.state.value.sentAt!
            : pair.mail.value.storedAt,
        pair.mail.recordKey,
      ],
      (a, b) => compareInstants(b[0], a[0]) || compareStrings(b[1], a[1]),
      'InvalidMailCursor',
      true,
    )
  }

  async getRecord<K extends EditableCollection>(
    store: Store,
    collection: K,
    recordKey: string,
  ) {
    const record = (await this.storeRows(store)).find(
      (r) => r.collection === collection && r.rkey === recordKey,
    )

    return record
      ? { recordKey, cid: record.cid, value: record.value as RecordTypes[K] }
      : null
  }

  async listRecords<K extends EditableCollection>(
    store: Store,
    collection: K,
    query: RecordListQuery,
  ) {
    const items: Snapshot<RecordTypes[K]>[] = (
      await this.storeRows(store, query)
    )
      .filter((r) => r.collection === collection)
      .map((r) => ({
        recordKey: r.rkey,
        cid: r.cid,
        value: r.value as RecordTypes[K],
      }))
    const drafts = collection === 'network.atmail.draft'

    return paginate(
      items,
      query,
      [store, collection],
      (item) => [
        item.value.$type === 'network.atmail.draft'
          ? item.value.updatedAt
          : item.value.name,
        item.recordKey,
      ],
      drafts
        ? (a, b) => compareInstants(b[0], a[0]) || compareStrings(b[1], a[1])
        : (a, b) => compareStrings(a[0], b[0]) || compareStrings(a[1], b[1]),
      'InvalidRecordCursor',
      drafts,
    )
  }

  async commit(
    plan: StorePlan,
    blobs: AttachmentData[],
    options: SyncRequest = {},
  ) {
    this.assertStore(plan.store)

    // Check the complete plan before uploading bytes or sending any write.
    // A read followed by an unconditional update cannot stand in for server CAS.
    if (
      plan.checks.some((check) => check.expected !== null) ||
      plan.writes.some((write) => write.action !== 'create') ||
      (plan.suppression && plan.suppression.remember !== 'retained')
    ) {
      throw new SpacesCasUnavailableError()
    }

    const paths = new Set<string>()
    const writes: {
      $type: string
      collection: string
      rkey: string
      value: unknown
    }[] = []

    for (const write of plan.writes) {
      if (write.action !== 'create') {
        throw new SpacesCasUnavailableError()
      }

      const path = write.value.$type + '/' + write.recordKey

      if (
        paths.has(path) ||
        !plan.checks.some(
          (c) =>
            c.collection === write.value.$type &&
            c.recordKey === write.recordKey &&
            c.expected === null,
        )
      ) {
        throw new AtmailError('InvalidStorePlan')
      }

      paths.add(path)
      await validateAtmail(write.value, {
        recordKey: write.recordKey,
        ownerDid: plan.store.ownerDid,
      })
      writes.push({
        $type: 'com.atproto.space.applyWrites#create',
        collection: write.value.$type,
        rkey: write.recordKey,
        value: write.value,
      })
    }

    if (paths.size !== plan.checks.length) {
      throw new SpacesCasUnavailableError()
    }

    if (plan.suppression) {
      const identity = plan.suppression.identity
      const key = await mailRecordKey(identity.sender, identity.messageId)

      if (
        identity.recipient !== plan.store.ownerDid ||
        plan.suppression.require !== 'not-deleted' ||
        !paths.has('network.atmail.mail/' + key) ||
        !paths.has('network.atmail.state/' + key)
      ) {
        throw new AtmailError('InvalidStorePlan')
      }

      writes.push({
        $type: 'com.atproto.space.applyWrites#create',
        collection: RETENTION,
        rkey: key,
        value: {
          $type: RETENTION,
          version: 1,
          ...identity,
          status: 'retained',
        },
      })
    } else if (
      writes.some(
        (w) =>
          !['network.atmail.draft', 'network.atmail.label'].includes(
            w.collection,
          ),
      )
    ) {
      throw new AtmailError('InvalidStorePlan')
    }

    for (const blob of plan.requiredBlobs) {
      const supplied = blobs.find(
        (supplied) => supplied.blob.ref.$link === blob.ref.$link,
      )

      if (!supplied) {
        throw new AtmailError('MissingBlob')
      }

      await validateBlob(blob, supplied.bytes)
    }

    await this.upload(blobs, options)

    if (!writes.length) {
      return
    }

    try {
      await this.network.own(
        'com.atproto.space.applyWrites',
        {
          space: plan.store.space,
          repo: plan.store.ownerDid,
          validate: false,
          writes,
        },
        { ...options, post: true },
      )
    } catch (error) {
      if (error instanceof RpcError && error.error === 'RecordAlreadyExists') {
        throw new WriteConflictError()
      }

      throw error
    }
  }

  private async ownRecord(space: string, collection: string, rkey: string) {
    try {
      const record = await this.network.own<{
        uri: string
        cid: string
        value: unknown
      }>('com.atproto.space.getRecord', {
        space,
        repo: this.network.options.did,
        collection,
        rkey,
      })

      if (
        record.uri !==
          `${space}/${this.network.options.did}/${collection}/${rkey}` ||
        (await recordCid(record.value)) !== record.cid
      ) {
        throw new AtmailError('RecordMismatch')
      }

      return record
    } catch (error) {
      if (
        error instanceof RpcError &&
        ['RecordNotFound', 'RepoNotFound'].includes(error.error)
      ) {
        return null
      }

      throw error
    }
  }

  private async createInternal(
    collection: string,
    rkey: string,
    value: unknown,
  ) {
    return this.network.own(
      'com.atproto.space.applyWrites',
      {
        space: this.network.options.store,
        repo: this.network.options.did,
        validate: false,
        writes: [
          {
            $type: 'com.atproto.space.applyWrites#create',
            collection,
            rkey,
            value,
          },
        ],
      },
      { post: true },
    )
  }

  async publishDelivery(
    delivery: PreparedDelivery,
    blobs: AttachmentData[],
  ): Promise<Publication> {
    if (this.#publishing.has(delivery.uri)) {
      throw new AtmailError('PublicationInProgress')
    }

    this.#publishing.add(delivery.uri)

    try {
      return await this.publishExact(delivery, blobs)
    } finally {
      this.#publishing.delete(delivery.uri)
    }
  }

  private async publishExact(
    delivery: PreparedDelivery,
    blobs: AttachmentData[],
  ): Promise<Publication> {
    const { did, store } = this.network.options
    const envelope = delivery.value.envelope as Envelope

    if (
      envelope.contents.sender !== did ||
      (await recordCid(delivery.value)) !== delivery.cid ||
      delivery.uri !==
        `${delivery.recipient.mailbox}/${did}/network.atmail.delivery/${delivery.recordKey}`
    ) {
      throw new AtmailError('PublicationMismatch')
    }

    const key = await recordCid({ uri: delivery.uri })
    const existing = await this.ownRecord(store, CONFIRMATION, key)

    if (existing) {
      const publication = existing.value as Publication

      if (
        publication.uri !== delivery.uri ||
        publication.cid !== delivery.cid
      ) {
        throw new AtmailError('PublicationMismatch')
      }

      return {
        uri: publication.uri,
        cid: publication.cid,
        confirmedAt: publication.confirmedAt,
      }
    }

    const attempted = await this.ownRecord(store, ATTEMPT, key)

    if (attempted) {
      const value = attempted.value as { uri?: string; cid?: string }

      if (value.uri !== delivery.uri || value.cid !== delivery.cid) {
        throw new AtmailError('PublicationMismatch')
      }
    }

    const remote = await this.ownRecord(
      delivery.recipient.mailbox,
      'network.atmail.delivery',
      delivery.recordKey,
    )

    if (remote && remote.cid !== delivery.cid) {
      throw new AtmailError('PublicationMismatch')
    }

    if (!remote) {
      if (attempted) {
        // Absence after an uncertain request might mean published then cleaned up.
        // Never turn that ambiguity into an automatic second publication.
        throw new AtmailError('PublicationUncertain')
      }

      await this.upload(blobs)
      await this.createInternal(ATTEMPT, key, {
        $type: ATTEMPT,
        version: 1,
        uri: delivery.uri,
        cid: delivery.cid,
      })
      const result = await this.network.own<{ uri: string; cid: string }>(
        'com.atproto.space.createRecord',
        {
          space: delivery.recipient.mailbox,
          repo: did,
          collection: 'network.atmail.delivery',
          rkey: delivery.recordKey,
          record: delivery.value,
          validate: false,
        },
        { post: true },
      )

      if (result.uri !== delivery.uri || result.cid !== delivery.cid) {
        throw new AtmailError('PublicationMismatch')
      }
    }

    const publication = {
      uri: delivery.uri,
      cid: delivery.cid,
      confirmedAt: new Date().toISOString(),
    }

    try {
      await this.createInternal(CONFIRMATION, key, {
        $type: CONFIRMATION,
        version: 1,
        ...publication,
      })
    } catch (error) {
      if (
        !(error instanceof RpcError && error.error === 'RecordAlreadyExists')
      ) {
        throw error
      }

      const other = await this.ownRecord(store, CONFIRMATION, key)
      const value = other?.value as Publication | undefined

      if (!value || value.uri !== delivery.uri || value.cid !== delivery.cid) {
        throw new AtmailError('PublicationMismatch')
      }

      return { uri: value.uri, cid: value.cid, confirmedAt: value.confirmedAt }
    }

    return publication
  }
}

function missingRepo(error: unknown) {
  return error instanceof RpcError && error.error === 'RepoNotFound'
}
