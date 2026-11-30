import {
  mailAttachments,
  replyAncestors,
  type SendOptions,
  type ReplyInput,
} from '../thread.js'
import { abortable } from '../cancellation.js'
import { MailboxSynchronizer } from '../mailbox-sync.js'
import type {
  MailboxProgressStore,
  MailboxSyncOptions,
  MailboxSyncResult,
  MailboxWatchOptions,
} from '../mailbox-sync.js'
import { isValidDid } from '@atproto/syntax'
import type { AtmailAdapter, ClientContext } from './adapter.js'
import type { AttachmentData, ComposeInput, Keyed } from '../compose.js'
import { createDraft, finalizeDraft } from '../compose.js'
import { discoverRecipient, resolveRecipients } from '../discovery.js'
import { recordCid, mailRecordKey } from '../encoding.js'
import { requireRule } from '../errors.js'
import { MailItem } from '../mail-item.js'
import {
  listStoredMail,
  type ListMailOptions,
  type MailPage,
} from '../mail-list.js'
import { validateMailSnapshot } from '../mail-snapshot.js'
import { inspectDelivery, readAttachments } from '../receive.js'
import type { MailPair } from '../send.js'
import { prepareSend, sentContext } from '../send.js'
import type {
  SaveCheckpoint,
  SendCheckpoint,
  SentMessage,
} from '../send-workflow.js'
import { runSend } from '../send-workflow.js'
import { parseSpaceAddress } from '../schema.js'
import { planRetention } from '../store.js'
import type { PairSnapshot } from '../store.js'
import { requireMailbox, effectiveLimits, type Limits } from '../validation.js'
import type { Draft, Envelope } from '../types.js'
import { Drafts, Labels } from '../saved-records.js'

export interface ClientCoreOptions {
  did: string
  mailbox: string
  store: string
  adapter: AtmailAdapter
  /** Optional durable local checkpoint storage for restart recovery. */
  saveCheckpoint?: SaveCheckpoint
  limits?: Partial<Limits>
  /** Optional local persistence for discovery and per-repository sync progress. */
  mailboxProgress?: MailboxProgressStore
}

const adapters = new WeakMap<AtmailClientCore, AtmailAdapter>()

/** Internal access for tests; not exported by the package. */
export function getClientAdapter(client: AtmailClientCore): AtmailAdapter {
  const adapter = adapters.get(client)
  requireRule(adapter, 'UnknownClient')

  return adapter
}

export type ReceiveResult =
  | { status: 'received' | 'duplicate'; mail: MailItem }
  | { status: 'alreadyDeleted' }

/** The application-facing API. Configure authenticated IO once; the client
 * handles record construction, discovery, validation, and conditional writes. */
export class AtmailClientCore {
  readonly drafts: Drafts
  readonly labels: Labels
  #context: ClientContext
  #mailbox: string
  #saveCheckpoint?: SaveCheckpoint
  #limits?: Partial<Limits>
  #sending = new Set<string>()
  #synchronizer: MailboxSynchronizer

  constructor(options: ClientCoreOptions) {
    requireRule(isValidDid(options.did), 'InvalidDid')
    requireMailbox(options.mailbox, options.did)
    const store = parseSpaceAddress(options.store)
    requireRule(
      store?.authority === options.did && store.type === 'network.atmail.store',
      'InvalidStore',
    )

    this.#context = {
      adapter: options.adapter,
      store: { ownerDid: options.did, space: options.store },
    }
    adapters.set(this, options.adapter)
    this.#mailbox = options.mailbox
    this.#saveCheckpoint = options.saveCheckpoint
    this.#limits = effectiveLimits(options.limits)
    this.drafts = new Drafts(this.#context, (draft, options) =>
      this.sendDraft(draft, options),
    )
    this.labels = new Labels(this.#context)
    this.#synchronizer = new MailboxSynchronizer({
      ...this.#context,
      mailbox: this.#mailbox,
      limits: this.#limits,
      progress: options.mailboxProgress,
      retain: (candidate, signal) => this.retainMail(candidate, signal),
    })
  }

  /** Start one new send. On SendError use resumeSend, not another send call. */
  async send(
    input: ComposeInput,
    options: SendOptions = {},
  ): Promise<SentMessage> {
    const resolved = await resolveRecipients(this.#context.adapter, input)
    const draft = await createDraft(resolved)

    return this.sendPreparedDraft(draft, draft.blobs, options)
  }

  /** Reply to retained mail; missing ancestors remain references. Recipients are
   * explicit so a client never exposes Bcc or expands the audience implicitly. */
  async reply(
    recordKey: string,
    input: ReplyInput,
    options: SendOptions = {},
  ): Promise<SentMessage> {
    const parent = await this.getMail(recordKey)
    requireRule(parent, 'MailNotFound')
    const envelope = parent.envelope as Envelope

    return this.send(
      {
        ...input,
        subject:
          input.subject ??
          (/^re:/i.test(envelope.contents.subject)
            ? envelope.contents.subject
            : 'Re: ' + envelope.contents.subject),
        ancestors: replyAncestors(envelope, parent.mail.envelopeCid.$link),
      },
      options,
    )
  }

  /** Resume exact prepared work; confirmed publications are never repeated. */
  async resumeSend(checkpoint: SendCheckpoint): Promise<SentMessage> {
    const input = structuredClone(checkpoint)
    const key = input.prepared.recordKey
    requireRule(!this.#sending.has(key), 'SendInProgress')
    this.#sending.add(key)

    try {
      return await runSend(this.#context, input, this.#saveCheckpoint)
    } finally {
      this.#sending.delete(key)
    }
  }

  async getMail(recordKey: string): Promise<MailItem | null> {
    const snapshot = await this.#context.adapter.getMail(
      this.#context.store,
      recordKey,
    )

    if (snapshot.kind !== 'present') {
      return null
    }

    await validateMailSnapshot(
      snapshot.pair,
      this.#context.store.ownerDid,
      recordKey,
    )

    return new MailItem(this.#context, snapshot.pair)
  }

  /** List retained mail; call syncMailbox separately when a refresh is needed. */
  listMail(options: ListMailOptions = {}): Promise<MailPage> {
    return listStoredMail(this.#context, options)
  }

  /** Discover and import available deliveries, returning counts for this pass. */
  syncMailbox(options: MailboxSyncOptions = {}): Promise<MailboxSyncResult> {
    return this.#synchronizer.sync(options)
  }

  /** Catch up, then yield newly imported mail until cancelled. */
  watchMailbox(options: MailboxWatchOptions = {}): AsyncGenerator<MailItem> {
    return this.#synchronizer.watch(options)
  }

  /** Import a specific known delivery URI. Discovery normally uses syncMailbox. */
  async receive(
    uri: string,
    options: { read?: boolean; labels?: string[]; signal?: AbortSignal } = {},
  ): Promise<ReceiveResult> {
    const source = await abortable(options.signal, () =>
      this.#context.adapter.getDelivery(uri, { signal: options.signal }),
    )
    requireRule(source.uri === uri, 'DeliveryUriMismatch')
    const candidate = await inspectDelivery(source, {
      ...options,
      ownerDid: this.#context.store.ownerDid,
      mailbox: this.#mailbox,
      limits: this.#limits,
    })

    return this.retainMail(candidate, options.signal)
  }

  private async retainMail(
    candidate: MailPair,
    signal?: AbortSignal,
  ): Promise<ReceiveResult> {
    const snapshot = await abortable(signal, () =>
      this.#context.adapter.getMail(this.#context.store, candidate.recordKey, {
        signal,
      }),
    )
    const retention = await planRetention(
      this.#context.store,
      candidate,
      snapshot.kind === 'absent'
        ? { kind: 'absent', copySave: 'never-attempted' }
        : snapshot,
    )

    if (retention.status === 'suppressed') {
      return { status: 'alreadyDeleted' }
    }

    if (retention.plan.writes.length === 0 && snapshot.kind === 'present') {
      return {
        status: 'duplicate',
        mail: new MailItem(this.#context, snapshot.pair),
      }
    }

    const envelope = candidate.mail.envelope as Envelope
    const blobs = await readAttachments(
      mailAttachments(envelope, candidate.mail.context),
      (blob, bounds) =>
        abortable(signal, () =>
          this.#context.adapter.readBlob(blob, {
            ...bounds,
            space: this.#mailbox,
            writer: envelope.contents.sender,
            signal,
          }),
        ),
    )
    await abortable(signal, () =>
      this.#context.adapter.commit(retention.plan, blobs, { signal }),
    )

    // Return the committed snapshot without a second read that might race a
    // later deletion. Future actions still use these exact observed CIDs.
    const pair =
      snapshot.kind === 'present'
        ? {
            recordKey: candidate.recordKey,
            mail: snapshot.pair.mail.value,
            state: snapshot.pair.state.value,
          }
        : candidate

    for (const write of retention.plan.writes) {
      if (write.action === 'delete') {
        continue
      }

      if (write.value.$type === 'network.atmail.mail') {
        pair.mail = write.value
      } else if (write.value.$type === 'network.atmail.state') {
        pair.state = write.value
      }
    }

    return {
      status: 'received',
      mail: new MailItem(this.#context, await snapshotPair(pair)),
    }
  }

  private async sendDraft(
    draft: Keyed<Draft>,
    options: SendOptions = {},
  ): Promise<SentMessage> {
    const blobs = await readAttachments(
      draft.value.attachments,
      (blob, bounds) =>
        this.#context.adapter.readBlob(blob, {
          ...bounds,
          space: this.#context.store.space,
          writer: this.#context.store.ownerDid,
        }),
    )

    return this.sendPreparedDraft(draft, blobs, options)
  }

  private async sendPreparedDraft(
    draft: Keyed<Draft>,
    blobs: AttachmentData[],
    options: SendOptions,
  ): Promise<SentMessage> {
    const message = await finalizeDraft(draft, this.#context.store.ownerDid)
    const targets = []

    for (const recipient of message.recipients) {
      targets.push(
        await discoverRecipient(this.#context.adapter, recipient.did),
      )
    }

    const policy = options.context ?? 'include'
    requireRule(
      policy === 'include' || policy === 'omit' || typeof policy === 'function',
      'InvalidContextPolicy',
    )
    const supplied = new Map<string, Envelope>()

    if (policy !== 'omit') {
      // A parent may itself carry older forwarded context. Collect all candidates
      // before resolving the path so a missing original can use that exact copy.
      for (const ref of message.envelope.contents.ancestors ?? []) {
        const key = await mailRecordKey(ref.sender, ref.messageId)
        const item = await this.getMail(key)

        if (!item) {
          continue
        }

        for (const envelope of [item.envelope as Envelope, ...item.context]) {
          supplied.set(await recordCid(envelope), envelope)
        }
      }
    }

    const available = (message.envelope.contents.ancestors ?? []).flatMap(
      (ref) => {
        const envelope = supplied.get(ref.envelopeCid.$link)

        return envelope ? [envelope] : []
      },
    )
    const context = new Map(
      targets.map((target) => [
        target.did,
        available.filter(
          (envelope) =>
            typeof policy !== 'function' ||
            policy(structuredClone(target), structuredClone(envelope)),
        ),
      ]),
    )
    const prepared = await prepareSend(message, targets, { context })
    const contextBlobs = await readAttachments(
      sentContext(prepared).flatMap((envelope) => envelope.attachments),
      (blob, bounds) =>
        this.#context.adapter.readBlob(blob, {
          ...bounds,
          space: this.#context.store.space,
          writer: this.#context.store.ownerDid,
        }),
    )

    return this.resumeSend({
      version: 1,
      store: this.#context.store.space,
      prepared,
      blobs: [...blobs, ...contextBlobs],
      publications: [],
      copySaveAttempted: false,
    })
  }
}

async function snapshotPair(pair: MailPair): Promise<PairSnapshot> {
  return {
    mail: {
      recordKey: pair.recordKey,
      value: pair.mail,
      cid: await recordCid(pair.mail),
    },
    state: {
      recordKey: pair.recordKey,
      value: pair.state,
      cid: await recordCid(pair.state),
    },
  }
}
