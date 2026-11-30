import {
  AtmailClient,
  SendError,
  type AtprotoSession,
  type SendCheckpoint,
} from '@atmail/sdk'

export interface PendingSends {
  save(checkpoint: SendCheckpoint): Promise<void>
}

export function createMailClient(
  session: AtprotoSession,
  spaces: { mailbox: string; store: string },
  pending: PendingSends,
) {
  return new AtmailClient({
    ...spaces,
    session,
    saveCheckpoint: (checkpoint) => pending.save(checkpoint),
  })
}

export async function sendNotes(client: AtmailClient) {
  return client.send({
    to: ['bob.example'],
    subject: 'Meeting notes',
    text: 'Here are the **notes** from today.',
    attachments: [
      {
        name: 'notes.txt',
        mimeType: 'text/plain',
        bytes: new TextEncoder().encode('Discuss the prototype.'),
      },
    ],
  })
}

// Called after reconnecting or loading a pending send at startup. No composing,
// rediscovery, manual CID handling, or republication of confirmed records.
export async function resumePending(
  client: AtmailClient,
  checkpoint: SendCheckpoint,
) {
  try {
    return await client.resumeSend(checkpoint)
  } catch (error) {
    if (error instanceof SendError) {
      console.error('Still pending:', error.cause)
    }

    throw error
  }
}

export async function importAndRead(client: AtmailClient, deliveryUri: string) {
  const result = await client.receive(deliveryUri)

  if (result.status === 'received') {
    console.log(result.mail.envelope)
    await result.mail.markRead()
  }

  return result
}
