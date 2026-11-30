// Development bootstrap for the pinned Spaces workspace build. These packages
// are not replaced with shims: the SDK uses the actual upstream implementations.
import { createRequire } from 'node:module'
import { mkdir, readFile, rm, symlink } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const upstream = path.resolve(process.argv[2])
const sdk = fileURLToPath(new URL('../', import.meta.url))
const require = createRequire(path.join(upstream, 'packages/pds/package.json'))

for (const name of [
  '@atproto/crypto',
  '@atproto/space',
  '@atproto/identity',
  '@atproto/lex-json',
  '@atproto/lex-data',
  '@atproto/syntax',
]) {
  let directory = path.dirname(require.resolve(name))
  while (
    JSON.parse(
      await readFile(path.join(directory, 'package.json')).catch(() => '{}'),
    ).name !== name
  ) {
    const parent = path.dirname(directory)

    if (parent === directory) {
      throw new Error('Cannot locate ' + name)
    }

    directory = parent
  }

  const target = path.join(sdk, 'node_modules', name)
  await mkdir(path.dirname(target), { recursive: true })
  await rm(target, { recursive: true, force: true })
  await symlink(directory, target)
}
