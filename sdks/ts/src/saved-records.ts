import type { SendOptions } from './thread.js'
import type { ClientContext, EditableCollection } from './internal/adapter.js'
import type { ComposeInput, Keyed } from './compose.js'
import { createDraft, createLabel } from './compose.js'
import { resolveRecipients } from './discovery.js'
import { recordCid } from './encoding.js'
import { requireRule } from './errors.js'
import type { SentMessage } from './send-workflow.js'
import type { Snapshot } from './store.js'
import { planCreate, planDelete, planUpdate } from './store.js'
import type { Draft, Label, Markdown, RecordTypes } from './types.js'
import { listStoredRecords, validateRecordSnapshot } from './record-list.js'
import type { ListRecordsOptions } from './record-list.js'

type SendDraft = (
  draft: Keyed<Draft>,
  options?: SendOptions,
) => Promise<SentMessage>

export type DraftEdit = ComposeInput

export interface DraftPage {
  items: SavedDraft[]
  cursor?: string
}

export interface LabelPage {
  items: MailLabel[]
  cursor?: string
}

/** Saved draft actions never claim a send or automatically delete the draft. */
export class SavedDraft {
  #context: ClientContext
  #snapshot: Snapshot<Draft>
  #send: SendDraft
  #deleted = false

  constructor(
    context: ClientContext,
    snapshot: Snapshot<Draft>,
    send: SendDraft,
  ) {
    this.#context = context
    this.#snapshot = structuredClone(snapshot)
    this.#send = send
  }

  get recordKey(): string {
    return this.#snapshot.recordKey
  }

  get value(): Draft {
    return structuredClone(this.#snapshot.value)
  }

  async update(changes: DraftEdit): Promise<this> {
    requireRule(!this.#deleted, 'DraftDeleted')
    const observed = structuredClone(this.#snapshot)
    const original = observed.value
    const { contents } = original
    const input = await resolveRecipients(this.#context.adapter, {
      to: changes.to ?? contents.to,
      cc: changes.cc ?? contents.cc,
      bcc: changes.bcc ?? original.bcc,
      subject: changes.subject ?? contents.subject,
      text: changes.text ?? (contents.body as Markdown).text,
      attachments: changes.attachments,
      ancestors: changes.ancestors ?? contents.ancestors,
    })
    const edited = await createDraft(input, { recordKey: observed.recordKey })
    const value: Draft = {
      ...original,
      ...edited.value,
      createdAt: original.createdAt,
      contents: { ...contents, ...edited.value.contents },
    }

    // A text-only edit reuses stored attachments; it need not download and
    // upload their bytes. Replacement files remain one indexed group.
    if (changes.attachments === undefined) {
      value.attachments = original.attachments
      value.contents.files = contents.files
    }

    if (changes.text === undefined) {
      value.contents.body = contents.body
    }

    const plan = await planUpdate(this.#context.store, observed, value)
    const cid = await recordCid(value)
    await this.#context.adapter.commit(plan, edited.blobs)
    this.#snapshot = { recordKey: observed.recordKey, value, cid }

    return this
  }

  send(options: SendOptions = {}): Promise<SentMessage> {
    requireRule(!this.#deleted, 'DraftDeleted')

    return this.#send({ recordKey: this.recordKey, value: this.value }, options)
  }

  async delete(): Promise<void> {
    requireRule(!this.#deleted, 'DraftDeleted')
    const plan = await planDelete(this.#context.store, this.#snapshot)
    await this.#context.adapter.commit(plan, [])
    this.#deleted = true
  }
}

export class Drafts {
  #context: ClientContext
  #send: SendDraft

  constructor(context: ClientContext, send: SendDraft) {
    this.#context = context
    this.#send = send
  }

  async create(input: ComposeInput = {}): Promise<SavedDraft> {
    const resolved = await resolveRecipients(this.#context.adapter, input)
    const draft = await createDraft(resolved)
    const plan = await planCreate(
      this.#context.store,
      draft.recordKey,
      draft.value,
    )
    const cid = await recordCid(draft.value)
    await this.#context.adapter.commit(plan, draft.blobs)

    return new SavedDraft(
      this.#context,
      { recordKey: draft.recordKey, value: draft.value, cid },
      this.#send,
    )
  }

  async get(recordKey: string): Promise<SavedDraft | null> {
    const snapshot = await readRecord(
      this.#context,
      'network.atmail.draft',
      recordKey,
    )

    return snapshot ? new SavedDraft(this.#context, snapshot, this.#send) : null
  }

  /** List saved drafts, most recently updated first. */
  async list(options: ListRecordsOptions = {}): Promise<DraftPage> {
    const page = await listStoredRecords(
      this.#context,
      'network.atmail.draft',
      options,
    )

    return {
      ...page,
      items: page.items.map(
        (snapshot) => new SavedDraft(this.#context, snapshot, this.#send),
      ),
    }
  }
}

export class MailLabel {
  #context: ClientContext
  #snapshot: Snapshot<Label>
  #deleted = false

  constructor(context: ClientContext, snapshot: Snapshot<Label>) {
    this.#context = context
    this.#snapshot = structuredClone(snapshot)
  }

  get id(): string {
    return this.#snapshot.recordKey
  }

  get name(): string {
    return this.#snapshot.value.name
  }

  get color(): string | undefined {
    return this.#snapshot.value.color
  }

  rename(name: string): Promise<this> {
    return this.update({ name })
  }

  setColor(color: string | null): Promise<this> {
    return this.update({ color })
  }

  async delete(): Promise<void> {
    requireRule(!this.#deleted, 'LabelDeleted')
    const plan = await planDelete(this.#context.store, this.#snapshot)
    await this.#context.adapter.commit(plan, [])
    this.#deleted = true
  }

  private async update(changes: {
    name?: string
    color?: string | null
  }): Promise<this> {
    requireRule(!this.#deleted, 'LabelDeleted')
    const observed = structuredClone(this.#snapshot)
    const value = structuredClone(observed.value)

    if (changes.name !== undefined) {
      value.name = changes.name
    }

    if (changes.color === null) {
      delete value.color
    } else if (changes.color !== undefined) {
      value.color = changes.color
    }

    const plan = await planUpdate(this.#context.store, observed, value)
    const cid = await recordCid(value)
    await this.#context.adapter.commit(plan, [])
    this.#snapshot = { recordKey: observed.recordKey, value, cid }

    return this
  }
}

export class Labels {
  #context: ClientContext

  constructor(context: ClientContext) {
    this.#context = context
  }

  async create(name: string, color?: string): Promise<MailLabel> {
    const label = await createLabel(name, color)
    const plan = await planCreate(
      this.#context.store,
      label.recordKey,
      label.value,
    )
    const cid = await recordCid(label.value)
    await this.#context.adapter.commit(plan, [])

    return new MailLabel(this.#context, {
      recordKey: label.recordKey,
      value: label.value,
      cid,
    })
  }

  async get(recordKey: string): Promise<MailLabel | null> {
    const snapshot = await readRecord(
      this.#context,
      'network.atmail.label',
      recordKey,
    )

    return snapshot ? new MailLabel(this.#context, snapshot) : null
  }

  /** List custom label definitions by name; fixed labels have no records. */
  async list(options: ListRecordsOptions = {}): Promise<LabelPage> {
    const page = await listStoredRecords(
      this.#context,
      'network.atmail.label',
      options,
    )

    return {
      ...page,
      items: page.items.map(
        (snapshot) => new MailLabel(this.#context, snapshot),
      ),
    }
  }
}

async function readRecord<K extends EditableCollection>(
  context: ClientContext,
  collection: K,
  recordKey: string,
): Promise<Snapshot<RecordTypes[K]> | null> {
  const snapshot = await context.adapter.getRecord(
    context.store,
    collection,
    recordKey,
  )

  if (!snapshot) {
    return null
  }

  return validateRecordSnapshot(context, collection, snapshot, recordKey)
}
