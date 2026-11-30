import { isValidDid } from '@atproto/syntax'
import { requireRule } from './errors.js'
import { AtmailClientCore } from './internal/client.js'
import type { SaveCheckpoint } from './send-workflow.js'
import type { MailboxProgressStore } from './mailbox-sync.js'
import type { Limits } from './validation.js'
import { SpacesAdapter } from './internal/spaces/adapter.js'
import type { AtprotoSession } from './session.js'

export type { AtprotoSession } from './session.js'

export type { ReceiveResult } from './internal/client.js'

export interface AtmailClientOptions {
  mailbox: string
  store: string
  saveCheckpoint?: SaveCheckpoint
  limits?: Partial<Limits>
  mailboxProgress?: MailboxProgressStore
  session: AtprotoSession
  network?: {
    /** Per-request timeout; defaults to 15 seconds. */
    timeoutMs?: number
    /** Maximum buffered repository snapshot; defaults to 32 MiB. */
    maxSnapshotBytes?: number
  }
}

/** Configure an authenticated AT Protocol session and spaces once.
 * Identity resolution, Spaces credentials and transport are handled internally. */
export class AtmailClient extends AtmailClientCore {
  constructor(options: AtmailClientOptions) {
    const session = options.session
    const did = session?.did
    requireRule(
      typeof did === 'string' &&
        isValidDid(did) &&
        typeof session.fetchHandler === 'function',
      'InvalidSession',
      'Provide a logged-in AT Protocol session with did and fetchHandler.',
    )
    const adapter = new SpacesAdapter({
      did,
      store: options.store,
      session,
      timeoutMs: options.network?.timeoutMs,
      maxSnapshotBytes: options.network?.maxSnapshotBytes,
    })
    super({
      did,
      adapter,
      mailbox: options.mailbox,
      store: options.store,
      saveCheckpoint: options.saveCheckpoint,
      limits: options.limits,
      mailboxProgress: options.mailboxProgress,
    })
  }
}
