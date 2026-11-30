import { randomUUID } from 'node:crypto'
import { resolveHistory } from './history.ts'
import {
  AtmailClient,
  SendError,
  type AtprotoSession,
  type ComposeInput,
  type Envelope,
  type MailItem,
  type Mail,
  type SendCheckpoint,
  type SendOptions,
} from '@atmail/sdk'
import { createActor, type Actor, type PdsName } from '../../e2e/src/client.ts'
import type {
  Account,
  Bootstrap,
  Message,
  MessageContent,
  SendInput,
  SendJob,
} from './types.ts'

export class HttpError extends Error {
  readonly status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

interface Profile {
  account: Account
  client: AtmailClient
  syncing?: Promise<unknown>
  jobs: Map<string, Job>
}
interface Job extends SendJob {
  fingerprint: string
  input: ComposeInput
  checkpoint?: SendCheckpoint
  replyTo?: string
}

/** The session owns authentication and PDS routing; only relative SDK requests
 * reach it. Tokens and temporary account passwords stay in the Node process. */
function sessionFor(actor: Actor): AtprotoSession {
  let refreshing: Promise<void> | undefined
  return {
    did: actor.did,
    async fetchHandler(pathname, init) {
      if (!pathname.startsWith('/xrpc/')) {
        throw new Error('Expected a PDS-relative XRPC path')
      }
      const request = () => {
        const headers = new Headers(init?.headers)
        headers.set('authorization', 'Bearer ' + actor.accessJwt)
        headers.set('x-atmail-client', actor.source)
        return fetch(new URL(pathname, actor.endpoint), { ...init, headers })
      }
      const response = await request()
      if (response.status !== 401) {
        return response
      }
      await response.body?.cancel()
      refreshing ??= actor
        .device(actor.source)
        .then((fresh) => {
          actor.accessJwt = fresh.accessJwt
        })
        .finally(() => {
          refreshing = undefined
        })
      await refreshing
      return request()
    },
  }
}

export class Demo {
  readonly instance = randomUUID()
  readonly profiles = new Map<string, Profile>()
  ready = false
  error?: string

  bootstrap(): Bootstrap {
    return {
      instance: this.instance,
      ready: this.ready,
      error: this.error,
      accounts: this.ready
        ? [...this.profiles.values()].map((p) => p.account)
        : [],
    }
  }

  async start() {
    const people: [string, string, PdsName][] = [
      ['alice', 'Alice', 'pds-a'],
      ['bob', 'Bob', 'pds-b'],
      ['carol', 'Carol', 'pds-c'],
    ]
    for (const [id, name, pds] of people) {
      const actor = await createActor(pds, 'demo-' + id)
      const mailbox = await actor.createSpace('mailbox')
      const store = await actor.createSpace('store')
      await actor.call(
        'com.atproto.repo.putRecord',
        {
          repo: actor.did,
          collection: 'network.atmail.declaration',
          rkey: 'self',
          record: {
            $type: 'network.atmail.declaration',
            versions: [1],
            mailbox,
          },
          validate: false,
        },
        'POST',
      )
      this.profiles.set(id, {
        account: { id, name, did: actor.did, pds },
        client: new AtmailClient({
          session: sessionFor(actor),
          mailbox,
          store,
        }),
        jobs: new Map(),
      })
    }

    // Seed through the same public SDK that handles user sends.
    const alice = this.profile('alice')
    const bob = this.profile('bob')
    const carol = this.profile('carol')
    await bob.client.send({
      to: [alice.account.did],
      subject: 'A first hello',
      text: 'Hi Alice,\n\nYour new mailbox is ready. Send a reply, or switch over to my account to see the conversation from this side.\n\nTalk soon,\nBob',
    })
    await carol.client.send({
      to: [alice.account.did],
      subject: 'Lunch on Friday?',
      text: 'Hey Alice,\n\nWould you be up for lunch on Friday? I found a little place near the park that looks worth trying.\n\nHow does 12:30 sound?\n\nCarol',
    })
    await alice.client.send({
      to: [bob.account.did, carol.account.did],
      subject: 'Good to have everyone here',
      text: 'Hi Bob and Carol,\n\nWelcome! I thought I would send one note to both of you to get us started.\n\nPick an account from the sidebar, take a look around, and send something back.\n\nAlice',
    })
    for (const p of this.profiles.values()) {
      const expected = p.account.id === 'alice' ? 2 : 1
      const deadline = Date.now() + 20_000
      while (true) {
        await this.sync(p.account.id)
        const page = await p.client.listMail({ view: 'inbox' })
        if (page.items.length >= expected) {
          break
        }
        if (Date.now() > deadline) {
          throw new Error('Demo seed delivery did not converge')
        }
        await new Promise((resolve) => setTimeout(resolve, 200))
      }
    }
    this.ready = true
  }

  profile(id: string): Profile {
    const profile = this.profiles.get(id)
    if (!profile) {
      throw new HttpError(404, 'Account not found')
    }
    return profile
  }

  async sync(id: string) {
    const profile = this.profile(id)
    profile.syncing ??= profile.client.syncMailbox().finally(() => {
      profile.syncing = undefined
    })
    await profile.syncing
  }

  person(did: string): Account {
    return (
      [...this.profiles.values()].find((p) => p.account.did === did)
        ?.account ?? {
        id: '',
        name: did,
        did,
        pds: '',
      }
    )
  }

  content(envelope: Envelope): MessageContent {
    return {
      sender: this.person(envelope.contents.sender),
      to: [...envelope.contents.to, ...envelope.contents.cc].map((did) =>
        this.person(did),
      ),
      subject: envelope.contents.subject,
      text:
        envelope.contents.body.$type === 'network.atmail.markdown'
          ? String(envelope.contents.body.text ?? '')
          : 'This message uses an unsupported body format.',
      createdAt: envelope.contents.createdAt,
    }
  }

  async message(
    item: MailItem,
    lookup: (key: string) => Promise<Mail | null>,
  ): Promise<Message> {
    const history = await resolveHistory(item.mail, lookup)
    return {
      ...this.content(item.envelope as Envelope),
      key: item.recordKey,
      placement: item.state.placement,
      history: history.map((entry) => {
        if (entry.source === 'missing') {
          return { source: 'missing', sender: this.person(entry.ref.sender) }
        }
        const content = this.content(entry.envelope)
        return entry.source === 'context'
          ? {
              source: 'context',
              content,
              sharedBy: this.person(entry.sharedBy),
            }
          : { source: 'stored', content }
      }),
    }
  }

  async list(id: string, view: 'inbox' | 'outbox', cursor?: string) {
    const client = this.profile(id).client
    const page = await client.listMail({ view, limit: 50, cursor })
    // Share lookups within this page only. Refreshes must see newly imported
    // ancestors, and account switches must never reuse another account's mail.
    const cached = new Map(
      page.items.map((item) => [
        item.recordKey,
        Promise.resolve<Mail | null>(item.mail),
      ]),
    )
    const lookup = (key: string) => {
      let found = cached.get(key)
      if (!found) {
        found = client.getMail(key).then((item) => item?.mail ?? null)
        cached.set(key, found)
      }
      return found
    }
    const items: Message[] = []
    for (const item of page.items) {
      items.push(await this.message(item, lookup))
    }
    return { items, cursor: page.cursor }
  }

  job(id: string, jobId: string): Job {
    const job = this.profile(id).jobs.get(jobId)
    if (!job) {
      throw new HttpError(404, 'Send not found')
    }
    return job
  }

  jobResult(job: Job): SendJob {
    return {
      id: job.id,
      state: job.state,
      recordKey: job.recordKey,
      error: job.error,
    }
  }

  async send(id: string, value: unknown): Promise<SendJob> {
    const profile = this.profile(id)
    const input = validateSend(value)
    if (
      input.to.some(
        (recipient) => recipient === id || !this.profiles.has(recipient),
      )
    ) {
      throw new HttpError(
        400,
        'Choose Bob, Carol, or Alice from another account',
      )
    }
    const fingerprint = JSON.stringify(input)
    const existing = profile.jobs.get(input.id)
    if (existing) {
      if (existing.fingerprint !== fingerprint) {
        throw new HttpError(
          409,
          'This send ID already belongs to a different message',
        )
      }
      return this.jobResult(existing)
    }
    if (profile.jobs.size >= 1000) {
      throw new HttpError(
        409,
        'This demo has reached its send limit. Restart the temporary workspace.',
      )
    }
    const compose: ComposeInput = {
      to: input.to.map((recipient) => this.profile(recipient).account.did),
      subject: input.subject,
      text: input.text,
    }
    if (input.replyTo) {
      const original = await profile.client.getMail(input.replyTo)
      if (!original) {
        throw new HttpError(404, 'The message being replied to was not found')
      }
    }
    // Check again after the reply lookup: concurrent identical POSTs must share
    // one send, including when the first HTTP response is lost.
    const raced = profile.jobs.get(input.id)
    if (raced) {
      if (raced.fingerprint !== fingerprint) {
        throw new HttpError(
          409,
          'This send ID already belongs to a different message',
        )
      }
      return this.jobResult(raced)
    }
    const job: Job = {
      id: input.id,
      fingerprint,
      input: compose,
      replyTo: input.replyTo,
      state: 'sending',
    }
    profile.jobs.set(job.id, job)
    this.run(profile, job)
    return this.jobResult(job)
  }

  resume(id: string, jobId: string): SendJob {
    const profile = this.profile(id)
    const job = this.job(id, jobId)
    if (job.state === 'failed') {
      this.run(profile, job)
    }
    return this.jobResult(job)
  }

  private run(profile: Profile, job: Job) {
    job.state = 'sending'
    job.error = undefined
    void (async () => {
      try {
        // This demo elides context for an ancestor's author or visible recipients.
        // Prior addressing is a best-effort hint, not proof of receipt.
        const options: SendOptions = {
          context: (recipient, envelope) =>
            envelope.contents.sender !== recipient.did &&
            ![...envelope.contents.to, ...envelope.contents.cc].includes(
              recipient.did,
            ),
        }
        const result = job.checkpoint
          ? await profile.client.resumeSend(job.checkpoint)
          : job.replyTo
            ? await profile.client.reply(job.replyTo, job.input, options)
            : await profile.client.send(job.input, options)
        job.recordKey = result.recordKey
        job.checkpoint = undefined
        job.state = 'sent'
      } catch (error) {
        if (error instanceof SendError) {
          job.checkpoint = error.checkpoint
        }
        job.state = 'failed'
        job.error =
          'Sending paused. Retry continues this message without starting another send.'
        console.error(
          'Demo send paused:',
          error instanceof Error ? error.message : 'Unknown error',
        )
      }
    })()
  }
}

function validateSend(value: unknown): SendInput {
  if (!value || typeof value !== 'object') {
    throw new HttpError(400, 'Expected a message')
  }
  const input = value as Partial<SendInput>
  if (
    typeof input.id !== 'string' ||
    !/^[0-9a-f-]{36}$/.test(input.id) ||
    !Array.isArray(input.to) ||
    input.to.length < 1 ||
    input.to.length > 2 ||
    input.to.some((id) => typeof id !== 'string') ||
    new Set(input.to).size !== input.to.length ||
    typeof input.subject !== 'string' ||
    input.subject.length > 200 ||
    typeof input.text !== 'string' ||
    !input.text.trim() ||
    input.text.length > 32_000 ||
    (input.replyTo !== undefined &&
      (typeof input.replyTo !== 'string' ||
        !/^[0-9a-f]{64}$/.test(input.replyTo)))
  ) {
    throw new HttpError(
      400,
      'Choose a recipient and enter a message (up to 32,000 characters)',
    )
  }
  return {
    id: input.id,
    to: input.to,
    subject: input.subject.trim(),
    text: input.text,
    ...(input.replyTo ? { replyTo: input.replyTo } : {}),
  }
}
