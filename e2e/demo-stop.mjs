import { spawn } from 'node:child_process'
import { readFile, rm } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const directory = fileURLToPath(new URL('.', import.meta.url))
const cache = path.join(directory, '.cache')
const stateFile = path.join(cache, 'demo.json')
const saved = await readFile(stateFile, 'utf8').catch((error) => {
  if (error.code !== 'ENOENT') {
    throw error
  }
})
if (!saved) {
  console.log('No saved Atmail demo to stop.')
  process.exit(0)
}
const state = JSON.parse(saved)
if (
  !/^atmail-e2e-[0-9a-f]{8}$/.test(state.project) ||
  typeof state.artifacts !== 'string' ||
  path.dirname(state.artifacts) !== path.join(directory, 'artifacts')
) {
  throw new Error('Invalid demo state; refusing to stop an unknown project')
}
const secrets = path.join(cache, state.project)
const child = spawn(
  'docker',
  [
    'compose',
    '-f',
    path.join(directory, 'compose.yaml'),
    '-f',
    path.join(secrets, 'identities.json'),
    '-p',
    state.project,
    'down',
    '--volumes',
    '--remove-orphans',
  ],
  {
    stdio: 'inherit',
    env: {
      ...process.env,
      ATMAIL_PKI: path.join(secrets, 'pki'),
      ATMAIL_PDS_ENV: path.join(secrets, 'pds.env'),
      ATMAIL_ARTIFACTS: state.artifacts,
    },
  },
)
const code = await new Promise((resolve, reject) => {
  child.on('error', reject)
  child.on('close', resolve)
})
if (code !== 0) {
  throw new Error(
    'Could not stop the demo; its state was kept for another attempt',
  )
}
await rm(secrets, { recursive: true, force: true })
await rm(stateFile)
console.log(
  'Stopped the Atmail demo and removed its accounts, volumes, and keys.',
)
