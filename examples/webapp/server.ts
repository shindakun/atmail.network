import http, { type IncomingMessage, type ServerResponse } from 'node:http'
import { readFile } from 'node:fs/promises'
import { Demo, HttpError } from './backend.ts'

const demo = new Demo()
const origin = new URL(
  process.env.ATMAIL_DEMO_ORIGIN ?? 'http://127.0.0.1:4173',
)
const allowedHosts = new Set([
  '127.0.0.1:' + origin.port,
  'localhost:' + origin.port,
])
const allowedOrigins = new Set(
  [...allowedHosts].map((host) => 'http://' + host),
)
const assets = new Map([
  ['/', ['index.html', 'text/html; charset=utf-8']],
  ['/app.js', ['app.js', 'text/javascript; charset=utf-8']],
  ['/styles.css', ['styles.css', 'text/css; charset=utf-8']],
])

function json(response: ServerResponse, data: unknown, status = 200) {
  response.writeHead(status, {
    'content-type': 'application/json; charset=utf-8',
  })
  response.end(JSON.stringify(data))
}

async function body(request: IncomingMessage): Promise<unknown> {
  if (request.headers['content-type']?.split(';')[0] !== 'application/json') {
    throw new HttpError(415, 'Expected application/json')
  }
  const chunks: Buffer[] = []
  let size = 0
  for await (const chunk of request) {
    size += chunk.length
    if (size > 128 * 1024) {
      throw new HttpError(413, 'Message too large')
    }
    chunks.push(chunk)
  }
  try {
    return JSON.parse(Buffer.concat(chunks).toString())
  } catch {
    throw new HttpError(400, 'Invalid JSON')
  }
}

async function route(request: IncomingMessage, response: ServerResponse) {
  response.setHeader('cache-control', 'no-store')
  response.setHeader('x-content-type-options', 'nosniff')
  response.setHeader('referrer-policy', 'no-referrer')
  response.setHeader(
    'content-security-policy',
    "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'",
  )
  const url = new URL(request.url ?? '/', origin)
  if (url.pathname === '/health') {
    return json(response, { ready: demo.ready }, demo.ready ? 200 : 503)
  }
  if (!allowedHosts.has(request.headers.host ?? '')) {
    throw new HttpError(403, 'This demo is available on localhost only')
  }
  if (
    request.method === 'POST' &&
    !allowedOrigins.has(request.headers.origin ?? '')
  ) {
    throw new HttpError(403, 'Same-origin requests are required')
  }
  if (request.method === 'GET' && assets.has(url.pathname)) {
    const [file, type] = assets.get(url.pathname)!
    response.writeHead(200, { 'content-type': type })
    response.end(await readFile(new URL('./dist/' + file, import.meta.url)))
    return
  }
  if (request.method === 'GET' && url.pathname === '/api/bootstrap') {
    return json(response, demo.bootstrap())
  }
  if (!demo.ready) {
    throw new HttpError(
      503,
      demo.error ?? 'The temporary workspace is starting',
    )
  }
  const match =
    /^\/api\/accounts\/(alice|bob|carol)\/(mail|sync|send|sends)(?:\/([0-9a-f-]{36})(\/resume)?)?$/.exec(
      url.pathname,
    )
  if (!match) {
    throw new HttpError(404, 'Not found')
  }
  const [, account, action, jobId, resume] = match
  if (action === 'mail' && request.method === 'GET' && !jobId) {
    const view = url.searchParams.get('view') ?? 'inbox'
    if (view !== 'inbox' && view !== 'outbox') {
      throw new HttpError(400, 'Unknown mailbox view')
    }
    return json(
      response,
      await demo.list(
        account,
        view,
        url.searchParams.get('cursor') ?? undefined,
      ),
    )
  }
  if (action === 'sync' && request.method === 'POST' && !jobId) {
    await body(request)
    await demo.sync(account)
    return json(response, { syncedAt: new Date().toISOString() })
  }
  if (action === 'send' && request.method === 'POST' && !jobId) {
    return json(response, await demo.send(account, await body(request)), 202)
  }
  if (action === 'sends' && jobId) {
    if (request.method === 'GET' && !resume) {
      return json(response, demo.jobResult(demo.job(account, jobId)))
    }
    if (request.method === 'POST' && resume) {
      await body(request)
      return json(response, demo.resume(account, jobId), 202)
    }
  }
  throw new HttpError(405, 'Method not allowed')
}

const server = http.createServer((request, response) => {
  void route(request, response).catch((error) => {
    if (!response.headersSent) {
      const status = error instanceof HttpError ? error.status : 502
      json(
        response,
        {
          error:
            error instanceof HttpError
              ? error.message
              : 'Could not reach the mailbox. Try refreshing.',
        },
        status,
      )
    } else {
      response.destroy()
    }
  })
})
server.requestTimeout = 30_000
server.headersTimeout = 10_000
server.listen(4173, '0.0.0.0', () => {
  console.log('Starting the Atmail demo workspace…')
  void demo
    .start()
    .then(() => {
      console.log('Atmail demo ready at ' + origin.origin)
    })
    .catch((error) => {
      demo.error =
        'The temporary workspace could not start. Check the demo container logs.'
      console.error(
        error instanceof Error ? error.message : 'Demo startup failed',
      )
      process.exitCode = 1
    })
})
