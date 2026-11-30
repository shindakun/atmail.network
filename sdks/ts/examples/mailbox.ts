import {
  AtmailClient,
  type AtprotoSession,
  type MailboxProgressStore,
  type MailItem,
} from '@atmail/sdk'

export function createMailboxClient(
  session: AtprotoSession,
  spaces: { mailbox: string; store: string },
  mailboxProgress?: MailboxProgressStore,
) {
  return new AtmailClient({
    ...spaces,
    session,
    mailboxProgress,
  })
}

// Refresh the first page after importing available deliveries.
export async function refreshMailbox(
  client: AtmailClient,
  signal?: AbortSignal,
) {
  await client.syncMailbox({
    signal,
    onRejected: ({ uri, error }) => {
      console.warn('Invalid delivery:', uri, error)
    },
  })

  return client.listMail({ view: 'inbox', limit: 50, signal })
}

// Load another page without starting another mailbox sync.
export async function listInbox(
  client: AtmailClient,
  cursor?: string,
  signal?: AbortSignal,
) {
  return client.listMail({ view: 'inbox', limit: 50, cursor, signal })
}

// Start this on application startup; abort the signal during shutdown.
// Watching includes catch-up, so no separate refresh is required.
export async function watchInbox(
  client: AtmailClient,
  signal: AbortSignal,
  onArrival: (mail: MailItem) => void | Promise<void>,
) {
  for await (const mail of client.watchMailbox({ signal })) {
    await onArrival(mail)
  }
}
