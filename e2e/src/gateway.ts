import http, { type IncomingMessage, type ServerResponse } from 'node:http'
import https from 'node:https'
import { lookup } from 'node:dns/promises'
import { appendFile, mkdir, readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import { Faults, type Fault } from './faults.ts'

interface Trace {
  sequence: number
  source: string
  target: string
  path: string
  fault?: string
  action?: string
  forwarded: boolean
  status?: number
  duplicateStatus?: number
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))
const pdsNames = ['pds-a', 'pds-b', 'pds-c']

async function bytes(req: IncomingMessage) {
  const chunks: Buffer[] = []
  let size = 0
  for await (const chunk of req) {
    size += chunk.length
    if (size > 32 * 1024 * 1024) {
      throw new Error('Request too large')
    }
    chunks.push(chunk)
  }
  return Buffer.concat(chunks)
}

function json(res: ServerResponse, value: unknown, status = 200) {
  res.writeHead(status, { 'content-type': 'application/json' })
  res.end(JSON.stringify(value))
}

export function createGateway(artifactDirectory: string) {
  const faults = new Faults()
  const documents = new Map<string, unknown>()
  const registrations = new Set<string>()
  const registrationKey = (target: string, space: string, token: string) =>
    JSON.stringify([target, space, token])
  const notifications: { target: string; body: Record<string, unknown> }[] = []
  const traces: Trace[] = []
  const pending = new Map<
    string,
    { phase: string; release: (forward: boolean) => void }
  >()
  const active = new Map<string, number>()
  const peaks = new Map<string, number>()

  async function hold(id: string, phase: string) {
    return new Promise<boolean>((resolve) => {
      const timer = setTimeout(() => {
        pending.delete(id)
        resolve(false)
      }, 30_000)
      pending.set(id, {
        phase,
        release: (forward) => {
          clearTimeout(timer)
          pending.delete(id)
          resolve(forward)
        },
      })
    })
  }

  let sequence = 0
  let logging = Promise.resolve()

  async function source(req: IncomingMessage) {
    if (typeof req.headers['x-atmail-client'] === 'string') {
      return req.headers['x-atmail-client']
    }
    const ip = req.socket.remoteAddress?.replace('::ffff:', '')
    for (const name of pdsNames) {
      if ((await lookup(name).catch(() => ({ address: '' }))).address === ip) {
        return name
      }
    }
    return 'unknown'
  }

  async function control(req: IncomingMessage, res: ServerResponse) {
    try {
      if (req.url === '/health') {
        return json(res, { ok: true })
      }
      if (req.url === '/traces') {
        return json(res, traces)
      }
      if (req.url === '/pending') {
        return json(
          res,
          [...pending].map(([id, gate]) => ({ id, phase: gate.phase })),
        )
      }
      if (req.url === '/metrics') {
        return json(res, Object.fromEntries(peaks))
      }
      if (req.url === '/notifications') {
        return json(res, notifications)
      }
      if (req.url === '/faults' && req.method === 'GET') {
        return json(res, faults.rules)
      }
      if (req.method !== 'POST') {
        return json(res, { error: 'NotFound' }, 404)
      }
      const body = JSON.parse((await bytes(req)).toString())
      if (req.url === '/release') {
        const gate = pending.get(body.id)
        if (!gate) {
          return json(res, { error: 'UnknownGate' }, 404)
        }
        gate.release(body.forward !== false)
        return json(res, { ok: true })
      }
      if (req.url === '/faults') {
        faults.set(body as Fault[])
        return json(res, { ok: true })
      }
      if (req.url === '/register') {
        registrations.add(registrationKey(body.target, body.space, body.token))
        return json(res, { ok: true })
      }
      if (req.url === '/document') {
        if (
          typeof body.did !== 'string' ||
          !/^did:web:(account-[0-9]+|lexicons)\.identity\.test$/.test(body.did)
        ) {
          return json(res, { error: 'InvalidDid' }, 400)
        }
        documents.set(body.did.slice('did:web:'.length), body.document)
        return json(res, { ok: true })
      }
      if (req.url === '/reset') {
        // Identities remain available to outstanding server work.
        faults.set([])
        for (const gate of pending.values()) {
          gate.release(false)
        }
        peaks.clear()
        notifications.length = 0
        traces.length = 0
        return json(res, { ok: true })
      }
      return json(res, { error: 'NotFound' }, 404)
    } catch (error) {
      json(res, { error: String(error) }, 400)
    }
  }

  async function route(req: IncomingMessage, res: ServerResponse) {
    const target = (req.headers.host ?? '').split(':')[0]
    const path = new URL(req.url ?? '/', 'https://test.invalid').pathname
    const entry: Trace = {
      sequence: ++sequence,
      source: await source(req),
      target,
      path,
      forwarded: false,
    }
    const metric = entry.source + ' ' + target + ' ' + path
    active.set(metric, (active.get(metric) ?? 0) + 1)
    peaks.set(metric, Math.max(peaks.get(metric) ?? 0, active.get(metric)!))
    const fault = faults.claim(entry)
    entry.fault = fault?.id
    entry.action = fault?.action
    try {
      const body = await bytes(req)
      if (fault?.action === 'delay') {
        await sleep(fault.delayMs ?? 1000)
      }
      if (
        fault?.action === 'hold-request' &&
        !(await hold(fault.id, 'before-forward'))
      ) {
        return req.socket.destroy()
      }
      if (fault?.action === 'drop-request') {
        return req.socket.destroy()
      }
      if (fault?.action === 'discard') {
        return json(res, {})
      }
      if (fault?.action === 'status') {
        entry.status = fault.status ?? 503
        if (fault.retryAfter !== undefined) {
          res.setHeader('retry-after', String(fault.retryAfter))
        }
        return json(res, { error: 'InjectedFault' }, entry.status)
      }
      if (target === 'identity.test' || target.endsWith('.identity.test')) {
        const document =
          path === '/.well-known/did.json' ? documents.get(target) : undefined
        return json(
          res,
          document ?? { error: 'UnknownDid' },
          document ? 200 : 404,
        )
      }
      if (target === 'client-a.test' || target === 'client-b.test') {
        const value = JSON.parse(body.toString())
        if (
          !registrations.has(registrationKey(target, value.space, value.token))
        ) {
          entry.status = 403
          return json(res, { error: 'UnknownRegistration' }, 403)
        }
        if (path === '/xrpc/com.atproto.space.confirmRegistration') {
          return json(res, { challenge: value.challenge })
        }
        if (path === '/xrpc/com.atproto.space.notifySpaceUpdate') {
          notifications.push({ target, body: value })
          if (fault?.action === 'duplicate') {
            notifications.push({ target, body: value })
          }
          entry.forwarded = true
          return json(res, {})
        }
        return json(res, { error: 'UnknownMethod' }, 404)
      }
      const service = target.replace('.test', '')
      if (!pdsNames.includes(service)) {
        return json(res, { error: 'UnknownHost' }, 404)
      }
      const forward = () =>
        new Promise<{
          status: number
          headers: http.IncomingHttpHeaders
          body: Buffer
        }>((resolve, reject) => {
          const headers = { ...req.headers }
          delete headers['x-atmail-client']
          const upstream = http.request(
            {
              hostname: service,
              port: 3000,
              path: req.url,
              method: req.method,
              headers,
            },
            async (response) => {
              try {
                resolve({
                  status: response.statusCode ?? 502,
                  headers: response.headers,
                  body: await bytes(response),
                })
              } catch (error) {
                reject(error)
              }
            },
          )
          upstream.setTimeout(90_000, () =>
            upstream.destroy(new Error('Upstream timeout')),
          )
          upstream.on('error', reject)
          upstream.end(body)
        })
      entry.forwarded = true
      const response = await forward()
      entry.status = response.status
      if (
        fault?.action === 'hold-response' &&
        !(await hold(fault.id, 'after-response'))
      ) {
        return req.socket.destroy()
      }
      if (fault?.action === 'oversize') {
        response.body = Buffer.alloc(2 * 1024 * 1024, 97)
        delete response.headers['transfer-encoding']
        if (fault.withoutLength) {
          delete response.headers['content-length']
        } else {
          response.headers['content-length'] = String(response.body.length)
        }
      }
      if (fault?.action === 'truncate' || fault?.action === 'stall-body') {
        res.writeHead(response.status, response.headers)
        res.flushHeaders()
        res.write(
          response.body.subarray(
            0,
            Math.max(1, Math.floor(response.body.length / 2)),
          ),
        )
        if (fault.action === 'stall-body') {
          await new Promise<void>((resolve) => {
            const timer = setTimeout(resolve, fault.delayMs ?? 5000)
            res.once('close', () => {
              clearTimeout(timer)
              resolve()
            })
          })
        } else {
          await sleep(20)
        }
        return res.destroy()
      }
      if (fault?.action === 'duplicate') {
        entry.duplicateStatus = (await forward()).status
      }
      if (fault?.action === 'drop-response') {
        return req.socket.destroy()
      }
      if (fault?.action === 'corrupt' && response.body.length) {
        response.body[response.body.length - 1] ^= 1
      }
      res.writeHead(response.status, response.headers)
      res.end(response.body)
    } catch (error) {
      if (!res.headersSent) {
        json(res, { error: 'GatewayFailure', message: String(error) }, 502)
      } else {
        res.destroy()
      }
    } finally {
      active.set(metric, active.get(metric)! - 1)
      traces.push(entry)
      // Trace metadata only: never persist passwords, bearer tokens, or mail bodies.
      logging = logging.then(() =>
        appendFile(
          artifactDirectory + '/network.jsonl',
          JSON.stringify(entry) + '\n',
        ),
      )
      logging.catch((error) => console.error('Trace write failed', error))
    }
  }

  return { control, route, faults, traces }
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const artifacts = process.env.ARTIFACT_DIRECTORY ?? '/artifacts'
  const pki = process.env.PKI_DIRECTORY ?? '/pki'
  await mkdir(artifacts, { recursive: true })
  const gateway = createGateway(artifacts)
  const options = {
    key: await readFile(pki + '/server.key'),
    cert: await readFile(pki + '/server.pem'),
  }
  https
    .createServer(options, (req, res) => void gateway.route(req, res))
    .listen(443, '0.0.0.0')
  http
    .createServer((req, res) => void gateway.control(req, res))
    .listen(8080, '0.0.0.0')
}
