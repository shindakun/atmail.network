import type { ClientContext } from './internal/adapter.js'
import { requireRule } from './errors.js'
import { recordCid } from './encoding.js'
import type { PairSnapshot, StateEdit } from './store.js'
import { planDeleteMail, planStateEdit } from './store.js'
import type { Envelope, Mail, State } from './types.js'

/** A mail snapshot with actions conditional on the version you observed.
 * Successful actions update this object. Conflicts leave it unchanged. */
export class MailItem {
  #context: ClientContext
  #snapshot: PairSnapshot
  #deleted = false

  constructor(context: ClientContext, snapshot: PairSnapshot) {
    this.#context = context
    this.#snapshot = structuredClone(snapshot)
  }

  get recordKey(): string {
    return this.#snapshot.mail.recordKey
  }

  get envelope(): Mail['envelope'] {
    return structuredClone(this.#snapshot.mail.value.envelope)
  }

  get mail(): Mail {
    return structuredClone(this.#snapshot.mail.value)
  }

  /** Forwarded ancestry supplied with this copy, not independently authenticated mail. */
  get context(): Envelope[] {
    return structuredClone(this.#snapshot.mail.value.context ?? [])
  }

  get state(): State {
    return structuredClone(this.#snapshot.state.value)
  }

  markRead(): Promise<this> {
    return this.update({ read: true })
  }

  markUnread(): Promise<this> {
    return this.update({ read: false })
  }

  archive(): Promise<this> {
    return this.addLabel('archive')
  }

  unarchive(): Promise<this> {
    return this.removeLabel('archive')
  }

  trash(): Promise<this> {
    return this.addLabel('trash')
  }

  restore(): Promise<this> {
    return this.removeLabel('trash')
  }

  screen(): Promise<this> {
    return this.addLabel('screen')
  }

  unscreen(): Promise<this> {
    return this.removeLabel('screen')
  }

  addLabel(label: string): Promise<this> {
    return this.update({ labels: [...new Set([...this.state.labels, label])] })
  }

  removeLabel(label: string): Promise<this> {
    return this.update({
      labels: this.state.labels.filter((value) => value !== label),
    })
  }

  setNotes(notes: string | null): Promise<this> {
    return this.update({ notes })
  }

  async update(edit: StateEdit): Promise<this> {
    requireRule(!this.#deleted, 'MailDeleted')
    const observed = structuredClone(this.#snapshot.state)
    const plan = await planStateEdit(this.#context.store, observed, edit)
    const write = plan.writes[0]

    if (!write || write.action === 'delete') {
      return this
    }

    const value = write.value as State
    const cid = await recordCid(value)
    await this.#context.adapter.commit(plan, [])
    this.#snapshot.state = { recordKey: observed.recordKey, value, cid }

    return this
  }

  /** Permanent deletion. Use trash() for recoverable removal from the view. */
  async delete(options: { scheduled?: boolean } = {}): Promise<void> {
    requireRule(!this.#deleted, 'MailDeleted')
    const plan = await planDeleteMail(
      this.#context.store,
      this.#snapshot,
      options,
    )
    await this.#context.adapter.commit(plan, [])
    this.#deleted = true
  }
}
