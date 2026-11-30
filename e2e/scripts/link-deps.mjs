import { createRequire } from 'node:module'
import { mkdir, readFile, symlink } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = path.resolve(process.argv[2])
const here = fileURLToPath(new URL('../', import.meta.url))
const require = createRequire(path.join(root, 'packages/pds/package.json'))
const packages = [
  '@atproto/crypto',
  '@atproto/space',
  '@atproto/lex-json',
  '@atproto/lex-data',
  '@atproto/syntax',
  '@atproto/xrpc-server',
]
for (const name of packages) {
  let directory = path.dirname(require.resolve(name))
  while (
    JSON.parse(
      await readFile(path.join(directory, 'package.json')).catch(() => '{}'),
    ).name !== name
  ) {
    const parent = path.dirname(directory)
    if (parent === directory) {
      throw new Error(`Cannot locate ${name}`)
    }
    directory = parent
  }
  for (const base of [here]) {
    const target = path.join(base, 'node_modules', name)
    await mkdir(path.dirname(target), { recursive: true })
    await symlink(directory, target)
  }
}
await mkdir(path.join(here, 'node_modules/@types'), { recursive: true })
await symlink(
  path.dirname(
    createRequire(path.join(root, 'package.json')).resolve(
      '@types/node/package.json',
    ),
  ),
  path.join(here, 'node_modules/@types/node'),
)
await mkdir(path.join(here, 'node_modules/@atmail'), { recursive: true })
await symlink(
  path.resolve(here, '../sdks/ts'),
  path.join(here, 'node_modules/@atmail/sdk'),
)

// The demo uses the same built SDK as the network suite.
const example = path.resolve(here, '../examples/webapp/node_modules/@atmail')
await mkdir(example, { recursive: true })
await symlink(path.resolve(here, '../sdks/ts'), path.join(example, 'sdk'))
