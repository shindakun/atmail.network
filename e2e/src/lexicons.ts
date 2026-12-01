import { readdir, readFile } from 'node:fs/promises'
import type { DidString } from '@atproto/syntax'
import { createActor } from './client.ts'

// The PDSes resolve every Lexicon through this account (PDS_LEXICON_AUTHORITY_DID
// in run.mjs). OAuth space scopes need the space types' Lexicons.
export const lexiconAuthority = 'did:web:lexicons.identity.test' as DidString

let published: Promise<void> | undefined

// Publish the Atmail Lexicons once per suite run.
export function publishLexicons(): Promise<void> {
  published ??= publish()
  return published
}

async function publish() {
  const actor = await createActor('pds-a', 'lexicons', {
    did: lexiconAuthority,
  })
  const root = new URL('../../lexicons/network/atmail/', import.meta.url)
  for (const dir of [root, new URL('adapter/', root)]) {
    for (const file of await readdir(dir)) {
      if (!file.endsWith('.json')) {
        continue
      }
      const doc = JSON.parse(await readFile(new URL(file, dir), 'utf8'))
      await actor.call(
        'com.atproto.repo.putRecord',
        {
          repo: actor.did,
          collection: 'com.atproto.lexicon.schema',
          rkey: doc.id,
          record: { $type: 'com.atproto.lexicon.schema', ...doc },
          validate: false,
        },
        'POST',
      )
    }
  }
}
