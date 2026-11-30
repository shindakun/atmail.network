import { writeFile, rename } from 'node:fs/promises'
import { serialize } from 'node:v8'
import type { Actor } from '../src/client.ts'
import { sdkFor } from '../src/sdk.ts'

process.once(
  'message',
  async (message: {
    actor: Actor
    mailbox: string
    store: string
    recipient: string
    checkpoint: string
  }) => {
    try {
      const { client } = sdkFor(message.actor, message.mailbox, message.store, {
        saveCheckpoint: async (checkpoint) => {
          await writeFile(message.checkpoint + '.tmp', serialize(checkpoint), {
            mode: 0o600,
          })
          await rename(message.checkpoint + '.tmp', message.checkpoint)
        },
      })
      await client.send({ to: [message.recipient], text: 'process crash' })
      process.send?.({ complete: true })
    } catch (error) {
      process.send?.({
        error: error instanceof Error ? error.message : String(error),
      })
    }
  },
)
