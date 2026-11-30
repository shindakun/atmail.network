import { AtmailClient, type AtmailClientOptions } from '@atmail/sdk'
import { getClientAdapter } from '../../sdks/ts/dist/internal/client.js'
import type { SpacesAdapter } from '../../sdks/ts/dist/internal/spaces/adapter.js'
import type { Actor } from './client.ts'

/** This is the ordinary public constructor; fault routing is an internal test hook. */
export function sdkFor(
  actor: Actor,
  mailbox: string,
  store: string,
  options: Pick<
    AtmailClientOptions,
    'saveCheckpoint' | 'mailboxProgress' | 'limits'
  > & { timeoutMs?: number } = {},
) {
  const routedFetch: typeof fetch = (input, init) => {
    const headers = new Headers(init?.headers)
    headers.set('x-atmail-client', actor.source)
    return fetch(input, { ...init, headers })
  }
  const session = {
    did: actor.did as string | undefined,
    async fetchHandler(pathname: string, init?: RequestInit) {
      if (!this.did || !pathname.startsWith('/xrpc/')) {
        throw new Error(
          'Session requires a logged-in DID and a PDS-relative XRPC path',
        )
      }
      const headers = new Headers(init?.headers)
      headers.set('authorization', 'Bearer ' + actor.accessJwt)
      return routedFetch(new URL(pathname, actor.endpoint), {
        ...init,
        headers,
      })
    },
  }
  const client = new AtmailClient({
    session,
    mailbox,
    store,
    network: { timeoutMs: options.timeoutMs },
    saveCheckpoint: options.saveCheckpoint,
    mailboxProgress: options.mailboxProgress,
    limits: options.limits,
  })
  const adapter = getClientAdapter(client) as SpacesAdapter
  adapter.network.options.fetch = routedFetch
  adapter.network.options.pageSize = 1
  return { client, adapter, session }
}
