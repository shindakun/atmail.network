import type { AtmailClient, DraftPage, LabelPage } from '@atmail/sdk'

// Open both lists without syncing mailbox deliveries.
export async function openSavedWork(
  client: AtmailClient,
  signal?: AbortSignal,
) {
  const [drafts, labels] = await Promise.all([
    client.drafts.list({ limit: 50, signal }),
    client.labels.list({ limit: 50, signal }),
  ])

  return { drafts, labels }
}

// Each cursor belongs to its own collection; absence means there is no next page.
export async function nextDraftPage(
  client: AtmailClient,
  current: DraftPage,
  signal?: AbortSignal,
): Promise<DraftPage | undefined> {
  if (!current.cursor) {
    return
  }

  return client.drafts.list({ cursor: current.cursor, signal })
}

export async function nextLabelPage(
  client: AtmailClient,
  current: LabelPage,
  signal?: AbortSignal,
): Promise<LabelPage | undefined> {
  if (!current.cursor) {
    return
  }

  return client.labels.list({ cursor: current.cursor, signal })
}
