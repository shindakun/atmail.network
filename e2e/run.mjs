import { spawn } from 'node:child_process'
import { randomBytes, randomUUID, createHash } from 'node:crypto'
import { readFile, writeFile, mkdir, rm, rename } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const directory = fileURLToPath(new URL('.', import.meta.url))
const root = path.resolve(directory, '..')
const pin = JSON.parse(await readFile(path.join(directory, 'upstream.json')))
const cache = path.join(directory, '.cache')
const artifacts = path.join(
  directory,
  'artifacts',
  new Date().toISOString().replaceAll(':', '-') +
    '-' +
    randomUUID().slice(0, 8),
)
const demo = process.argv.includes('--demo')
const demoTest = process.argv.includes('--demo-test')
const demoState = path.join(cache, 'demo.json')
const demoPort = Number(
  process.argv.find((arg) => arg.startsWith('--port='))?.slice(7) ?? 4173,
)
if (!Number.isInteger(demoPort) || demoPort < 1024 || demoPort > 65535) {
  throw new Error('Demo port must be an integer between 1024 and 65535')
}
if (demo && (await readFile(demoState, 'utf8').catch(() => ''))) {
  throw new Error(
    'A demo already has saved state. Run npm run demo:stop first.',
  )
}
// --atmaild runs the demo service on the Go server instead of the Node one.
const atmaild = process.argv.includes('--atmaild')
const benchmark = process.argv.includes('--latency')
if ([demo, demoTest, benchmark].filter(Boolean).length > 1) {
  throw new Error('Choose one runner mode')
}
if (atmaild && !demo && !demoTest) {
  throw new Error('--atmaild applies to --demo and --demo-test only')
}
const benchmarkArgs = process.argv
  .slice(2)
  .filter((arg) => !['--latency', '--no-build'].includes(arg))
const project = 'atmail-e2e-' + randomUUID().slice(0, 8)
const secrets = path.join(cache, project)
await mkdir(cache, { recursive: true })
await mkdir(artifacts, { recursive: true })
const env = {
  ...process.env,
  ATMAIL_ARTIFACTS: artifacts,
  ATMAIL_DEMO_ORIGIN: `http://127.0.0.1:${demoPort}`,
  ATMAIL_PKI: path.join(secrets, 'pki'),
  ATMAIL_PDS_ENV: path.join(secrets, 'pds.env'),
  ATMAIL_DEMO_ENTRY: atmaild ? 'atmaild-demo.ts' : 'server.ts',
}
const override = path.join(secrets, 'identities.json')
const composeArgs = [
  'compose',
  '-f',
  path.join(directory, 'compose.yaml'),
  '-f',
  override,
  '-p',
  project,
]
const children = new Set()
const cancellation = new AbortController()
let stopping = false
let composeReady = false
let keepDemo = false
let lifecycleBusy = false
let polling

async function command(program, args, options = {}) {
  if (stopping && !options.cleanup) {
    throw new Error('Run interrupted')
  }
  const child = spawn(program, args, {
    cwd: root,
    env,
    stdio: ['ignore', 'pipe', 'pipe'],
    ...options,
  })
  children.add(child)
  const output = []
  child.stdout.on('data', (data) => {
    if (!options.quiet) {
      process.stdout.write(data)
    }
    output.push(data)
  })
  child.stderr.on('data', (data) => {
    if (!options.quiet) {
      process.stderr.write(data)
    }
    output.push(data)
  })
  const code = await new Promise((resolve, reject) => {
    child.on('error', reject)
    child.on('close', resolve)
  }).finally(() => children.delete(child))
  if (options.log) {
    await writeFile(path.join(artifacts, options.log), Buffer.concat(output))
  }
  if (code !== 0 && !options.allowFailure) {
    throw new Error(`${program} ${args.join(' ')} exited ${code}`)
  }
  return { code, output: Buffer.concat(output).toString() }
}
const compose = (args, options) =>
  command('docker', [...composeArgs, ...args], options)

async function prepareSource() {
  const source = path.join(cache, 'atproto')
  const marker = path.join(source, '.atmail-pin')
  if ((await readFile(marker, 'utf8').catch(() => '')) === pin.revision) {
    return source
  }
  const response = await fetch(
    `https://codeload.github.com/bluesky-social/atproto/tar.gz/${pin.revision}`,
    {
      signal: AbortSignal.any([
        cancellation.signal,
        AbortSignal.timeout(120_000),
      ]),
    },
  )
  if (!response.ok) {
    throw new Error('Could not fetch pinned Spaces source')
  }
  const bytes = Buffer.from(await response.arrayBuffer())
  if (createHash('sha256').update(bytes).digest('hex') !== pin.archiveSha256) {
    throw new Error('Spaces archive digest mismatch')
  }
  await writeFile(path.join(cache, 'source.tar.gz'), bytes)
  await rm(source, { recursive: true, force: true })
  await mkdir(source, { recursive: true })
  await command('tar', [
    '-xzf',
    path.join(cache, 'source.tar.gz'),
    '-C',
    source,
    '--strip-components=1',
  ])
  await writeFile(marker, pin.revision)
  return source
}

async function preparePki() {
  const pki = env.ATMAIL_PKI
  await mkdir(pki, { recursive: true })
  await writeFile(
    path.join(pki, 'openssl.cnf'),
    `[req]
distinguished_name=dn
prompt=no
[dn]
CN=Atmail temporary test CA
[ca_ext]
basicConstraints=critical,CA:TRUE
keyUsage=critical,keyCertSign,cRLSign
[server_ext]
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:pds-a.test,DNS:pds-b.test,DNS:pds-c.test,DNS:identity.test,DNS:*.identity.test,DNS:client-a.test,DNS:client-b.test
`,
  )
  const config = path.join(pki, 'openssl.cnf')
  await command('openssl', [
    'req',
    '-x509',
    '-newkey',
    'rsa:2048',
    '-nodes',
    '-days',
    '2',
    '-config',
    config,
    '-extensions',
    'ca_ext',
    '-keyout',
    path.join(pki, 'ca.key'),
    '-out',
    path.join(pki, 'ca.pem'),
  ])
  await command('openssl', [
    'req',
    '-newkey',
    'rsa:2048',
    '-nodes',
    '-subj',
    '/CN=Atmail private network',
    '-keyout',
    path.join(pki, 'server.key'),
    '-out',
    path.join(pki, 'server.csr'),
  ])
  await command('openssl', [
    'x509',
    '-req',
    '-in',
    path.join(pki, 'server.csr'),
    '-CA',
    path.join(pki, 'ca.pem'),
    '-CAkey',
    path.join(pki, 'ca.key'),
    '-CAcreateserial',
    '-days',
    '2',
    '-extfile',
    config,
    '-extensions',
    'server_ext',
    '-out',
    path.join(pki, 'server.pem'),
  ])
  const hex = () => randomBytes(32).toString('hex')
  await writeFile(
    env.ATMAIL_PDS_ENV,
    [
      'PDS_JWT_SECRET=' + hex(),
      'PDS_ADMIN_PASSWORD=' + hex(),
      'PDS_DPOP_SECRET=' + hex(),
      'PDS_PLC_ROTATION_KEY_K256_PRIVATE_KEY_HEX=' + hex(),
      // Space scopes need each space type's Lexicon. The suite publishes the
      // Atmail Lexicons in this account (e2e/src/lexicons.ts).
      'PDS_LEXICON_AUTHORITY_DID=did:web:lexicons.identity.test',
    ].join('\n') + '\n',
    { mode: 0o600 },
  )
  await writeFile(
    override,
    JSON.stringify({
      ...(demo ? { networks: { web: {} } } : {}),
      services: {
        ...(demo
          ? {
              demo: {
                ports: [`127.0.0.1:${demoPort}:4173`],
                networks: ['private', 'web'],
              },
            }
          : {}),
        gateway: {
          networks: {
            private: {
              aliases: [
                ...Array.from(
                  { length: 256 },
                  (_, i) => 'account-' + i + '.identity.test',
                ),
                'lexicons.identity.test',
              ],
            },
          },
        },
      },
    }),
  )
}

// The containers never receive the Docker socket. Only this host process can
// restart this run's three known services, in response to a test rendezvous file.
async function lifecycle() {
  if (lifecycleBusy || stopping) {
    return
  }
  lifecycleBusy = true
  const requestFile = path.join(artifacts, 'restart-request.json')
  try {
    const request = JSON.parse(await readFile(requestFile, 'utf8'))
    await rm(requestFile)
    if (
      !/^[0-9a-f-]{36}$/.test(request.id) ||
      !['pds-a', 'pds-b', 'pds-c'].includes(request.service) ||
      !['restart', 'crash'].includes(request.mode ?? 'restart')
    ) {
      throw new Error('Invalid restart request')
    }
    let result
    if (request.mode === 'crash') {
      result = await compose(['kill', '--signal', 'SIGKILL', request.service], {
        allowFailure: true,
      })
      if (result.code === 0) {
        result = await compose(['start', request.service], {
          allowFailure: true,
        })
      }
    } else {
      result = await compose(['restart', request.service], {
        allowFailure: true,
      })
    }
    const response = path.join(artifacts, request.id + '.json')
    await writeFile(
      response + '.tmp',
      JSON.stringify({
        ok: result.code === 0,
        mode: request.mode ?? 'restart',
      }),
    )
    await rename(response + '.tmp', response)
  } catch (error) {
    if (error.code !== 'ENOENT') {
      console.error('Lifecycle control:', error)
    }
  } finally {
    lifecycleBusy = false
  }
}

for (const signal of ['SIGINT', 'SIGTERM']) {
  process.on(signal, () => {
    stopping = true
    cancellation.abort()
    for (const child of children) {
      child.kill('SIGTERM')
    }
  })
}

let status = 1
try {
  await command('docker', ['info', '--format', '{{.ServerVersion}}'])
  if (!process.argv.includes('--no-build')) {
    const source = await prepareSource()
    await command(
      'docker',
      ['build', '--target', 'pds-build', '-t', pin.image, source],
      { log: 'pds-build.log' },
    )
    await command(
      'docker',
      [
        'build',
        '-f',
        path.join(directory, 'Dockerfile'),
        '-t',
        'atmail-network-suite:local',
        root,
      ],
      { log: 'suite-build.log' },
    )
  }
  await preparePki()
  composeReady = true
  const image = await command('docker', [
    'image',
    'inspect',
    pin.image,
    '--format',
    '{{.Id}}',
  ])
  const harnessImage = await command('docker', [
    'image',
    'inspect',
    'atmail-network-suite:local',
    '--format',
    '{{.Id}}',
  ])
  await writeFile(
    path.join(artifacts, 'run.json'),
    JSON.stringify(
      {
        project,
        upstream: pin,
        image: image.output.trim(),
        harnessImage: harnessImage.output.trim(),
        startedAt: new Date().toISOString(),
        strictCapabilities: env.ATMAIL_STRICT_CAPABILITIES === '1',
        mode: demo
          ? 'demo'
          : demoTest
            ? 'demo-test'
            : benchmark
              ? 'latency'
              : 'correctness',
        benchmarkArgs: benchmark ? benchmarkArgs : undefined,
      },
      null,
      2,
    ),
  )
  if (!demo && !demoTest) {
    polling = setInterval(() => void lifecycle(), 200)
  }
  await compose(['up', '-d', '--wait', 'gateway', 'pds-a', 'pds-b', 'pds-c'])
  if (demo || demoTest) {
    await compose(['up', '-d', '--wait', '--wait-timeout', '180', 'demo'])
  }
  if (demo) {
    await writeFile(
      demoState,
      JSON.stringify({ project, artifacts, port: demoPort }, null, 2),
      { flag: 'wx' },
    )
    keepDemo = true
    status = 0
    console.log(`Atmail demo: ${env.ATMAIL_DEMO_ORIGIN}`)
    console.log(
      'Three temporary accounts are ready. Stop and erase them with npm run demo:stop.',
    )
  } else {
    const result = await compose(
      [
        'run',
        '--rm',
        '--no-deps',
        'tests',
        ...(demoTest
          ? [
              'node',
              '--test',
              '../examples/webapp/demo.test.ts',
              '../examples/webapp/history.test.ts',
            ]
          : benchmark
            ? ['node', 'benchmarks/latency.ts', ...benchmarkArgs]
            : []),
      ],
      { allowFailure: true, log: 'tests.log' },
    )
    status = result.code ?? 1
  }
} catch (error) {
  console.error(error)
  await writeFile(path.join(artifacts, 'runner-error.txt'), String(error))
} finally {
  stopping = true
  clearInterval(polling)
  while (lifecycleBusy) {
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
  if (composeReady && !keepDemo) {
    await compose(['logs', '--no-color'], {
      allowFailure: true,
      cleanup: true,
      quiet: true,
      log: 'services.log',
    })
    await compose(['down', '--volumes', '--remove-orphans'], {
      allowFailure: true,
      cleanup: true,
    })
  }
  if (!keepDemo) {
    await rm(secrets, { recursive: true, force: true })
  }
  console.log('Artifacts:', artifacts)
}
process.exitCode = status
