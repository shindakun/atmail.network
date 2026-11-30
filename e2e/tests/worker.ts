import { readFile, writeFile, rename } from 'node:fs/promises'
import { Actor, publish } from '../src/client.ts'
import type { PreparedDelivery } from '@atmail/sdk'

process.once(
  'message',
  async (job: {
    actor: ConstructorParameters<typeof Actor>[0]
    checkpoint: string
  }) => {
    try {
      const saved = JSON.parse(await readFile(job.checkpoint, 'utf8')) as {
        delivery: PreparedDelivery
        published: boolean
      }
      await publish(new Actor(job.actor), saved.delivery)
      saved.published = true
      await writeFile(job.checkpoint + '.tmp', JSON.stringify(saved))
      await rename(job.checkpoint + '.tmp', job.checkpoint)
      process.send?.({ ok: true })
      process.disconnect()
    } catch (error) {
      process.send?.({ ok: false, error: String(error) })
      process.disconnect()
    }
  },
)
