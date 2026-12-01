// Generates cross-implementation vectors for the Spaces read path from an
// @atproto/space checkout, and verifies values produced by another
// implementation. See docs/0003-m1-plan.md §6.2.
//
//   node scripts/space-vectors.mjs <atproto>            write conformance/fixtures/spaces
//   node scripts/space-vectors.mjs <atproto> --check    fail if the committed files differ
//   node scripts/space-vectors.mjs <atproto> --verify <file>
//
// <atproto> is a checkout at the pinned Spaces revision with @atproto/space built.
// Every expected outcome comes from running the upstream code. Keys are derived
// from fixed labels and P-256 signing is deterministic (RFC 6979), so the output
// is byte-stable.

import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { createRequire } from 'node:module'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const PINNED_REVISION = '355b73380411a24c751b9896ee9e17f5b593bca7'

const project = fileURLToPath(new URL('../', import.meta.url))
const outDir = path.join(project, 'conformance/fixtures/spaces')

const args = process.argv.slice(2)
const atproto = args[0] && !args[0].startsWith('--') ? path.resolve(args[0]) : undefined
if (!atproto) {
  console.error('Usage: node scripts/space-vectors.mjs <atproto> [--check | --verify <file>]')
  process.exit(2)
}
const mode = args[1] ?? '--write'
if (!['--write', '--check', '--verify'].includes(mode) || (mode === '--verify') !== Boolean(args[2])) {
  console.error(`Unknown arguments: ${args.slice(1).join(' ')}`)
  process.exit(2)
}

const revision = execFileSync('git', ['-C', atproto, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim()
if (revision !== PINNED_REVISION) {
  console.error(`${atproto} is at ${revision}; the vectors need ${PINNED_REVISION}.`)
  process.exit(1)
}

// The upstream packages are ESM and resolve their dependencies from
// packages/space, so every import goes through that package's resolver.
const spaceDir = path.join(atproto, 'packages/space')
const resolve = createRequire(path.join(spaceDir, 'package.json')).resolve
const load = (name) => import(pathToFileURL(resolve(name)).href)
const space = await import(pathToFileURL(path.join(spaceDir, 'dist/index.js')).href)
const httpSig = await import(pathToFileURL(path.join(spaceDir, 'dist/http-signature.js')).href)
const crypto = await load('@atproto/crypto')
const cbor = await load('@atproto/lex-cbor')
const lexData = await load('@atproto/lex-data')
const sf = await load('structured-headers')
// multiformats exports its bases under the ESM "import" condition only, so
// resolve the package directory and import the files.
// lex-data resolves to <lex-data>/dist/index.js; pnpm links its dependencies
// into <lex-data>/node_modules.
const multiformats = path.resolve(path.dirname(resolve('@atproto/lex-data')), '../node_modules/multiformats')
const { base58btc } = await import(pathToFileURL(path.join(multiformats, 'dist/src/bases/base58.js')).href)
const { base32upper } = await import(pathToFileURL(path.join(multiformats, 'dist/src/bases/base32.js')).href)

// ---- Helpers ----

const utf8 = (s) => new TextEncoder().encode(s)
const hex = (b) => Buffer.from(b).toString('hex')
const fromHex = (s) => new Uint8Array(Buffer.from(s, 'hex'))
const b64 = (b) => Buffer.from(b).toString('base64')
const b64url = (b) => Buffer.from(b).toString('base64url')
const sha256 = (b) => new Uint8Array(createHash('sha256').update(b).digest())
const concat = (...parts) => {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
  let at = 0
  for (const p of parts) {
    out.set(p, at)
    at += p.length
  }
  return out
}

// A fixed private key per label. Every label here yields a valid scalar.
const seed = (label) => sha256(utf8(`atmail-space-vectors/${label}`))
const p256 = (label) => crypto.P256Keypair.import(seed(label))
const k256 = (label) => crypto.Secp256k1Keypair.import(seed(label))

// The result of running upstream code: { ok: true, ...result } or the error it threw.
async function outcome(fn) {
  try {
    const result = await fn()
    return { ok: true, ...(result ?? {}) }
  } catch (err) {
    return { ok: false, error: err.constructor.name, message: err.message }
  }
}

// Atproto JSON to data model: $link to CID, $bytes to bytes.
function toLex(value) {
  if (Array.isArray(value)) return value.map(toLex)
  if (value && typeof value === 'object') {
    const keys = Object.keys(value)
    if (keys.length === 1 && keys[0] === '$link') return lexData.parseCid(value.$link)
    if (keys.length === 1 && keys[0] === '$bytes') return lexData.fromBase64(value.$bytes)
    return Object.fromEntries(keys.map((k) => [k, toLex(value[k])]))
  }
  return value
}

const commitJSON = (c) => ({ ver: c.ver, repo: c.repo, space: c.space, rev: c.rev, data: hex(c.data) })
const fixtureRecord = async (name) => JSON.parse(await readFile(path.join(project, 'conformance/fixtures/records', name), 'utf8'))

// ---- Shared actors ----

const AUTHORITY = 'did:example:bob'
const WRITER = 'did:example:alice'
const SPACE = `at:space/${AUTHORITY}/network.atmail.mailbox/incoming`
const REV = '3mbcq3p7ad42b'
const OTHER_REV = '3mbcq3p7ad42c'

const kemKey = await p256('kem/recipient')
const keyShareKey = await p256('kem/ephemeral')
const keyShare = keyShareKey.did()
const sharedSecret = space.decapsulate(kemKey, keyShare)
const otherSecret = sha256(utf8('atmail-space-vectors/other-secret'))

// ---- Records ----

const delivery = await fixtureRecord('delivery.json')
const mailKey = hex(sha256(cbor.encode([delivery.envelope.contents.sender, delivery.envelope.contents.messageId])))
const RECORD_INPUTS = [
  { collection: 'network.atmail.delivery', rkey: mailKey, json: delivery },
  { collection: 'network.atmail.delivery', rkey: '3mbcq3p7ad401', json: { $type: 'network.atmail.test', text: 'hello' } },
  { collection: 'network.atmail.test', rkey: '3mbcq3p7ad402', json: { $type: 'network.atmail.test', text: 'world' } },
]
const records = []
for (const r of RECORD_INPUTS) {
  const s = await space.serializeRecord(r.collection, r.rkey, toLex(r.json))
  records.push({ ...r, bytes: s.bytes, cid: s.cid })
}
records.sort((a, b) => Buffer.compare(Buffer.from(`${a.collection}/${a.rkey}`), Buffer.from(`${b.collection}/${b.rkey}`)))
const ctx = { space: SPACE, repo: WRITER, rev: REV }
const commit = space.RepoCommit.fromRecords(records).toCommit(ctx)

function macHeaders(profile, create, { request = space.formatMacRequest(profile, keyShare), secret = sharedSecret } = {}) {
  const parsed = space.parseMacRequest(request, profile)
  return create({ ...parsed, sharedSecret: secret }).headers
}
const commitHeaders = (c = commit, opts) =>
  macHeaders(space.COMMIT_MAC_PROFILE, (p) => space.createCommitMacHeaders(c, p), opts)

// ---- kem.json ----

async function kemVectors() {
  const cases = []
  // The upstream known answer (kem.test.ts): enc and skRm from the HPKE test
  // vectors, secret from Go crypto/hpke with info "atproto-mac".
  const katKey = await crypto.P256Keypair.import(fromHex('62c3868357a464f8461d03aa0182c7cebcde841036aea7230ddc7339f1088346'))
  const katEnc = fromHex(
    '04d804370b7e24b94749eb1dc8df6d4d4a5d75f9effad01739ebcad5c54a40d57aaa8b4190fc124dbde2e4f1e1d1b012a3bc4038157dc29b55533a932306d8d38d',
  )
  const katShare = crypto.formatDidKey(crypto.P256_JWT_ALG, katEnc)
  const katSecret = space.decapsulate(katKey, katShare)
  assert.equal(hex(katSecret), '2060e0558d1b34c10086bc137f849bb79ba59fcdc30544418e35c9cd301f0d0d')
  cases.push({
    name: 'upstream-hpke-kat',
    recipientPrivateKey: '62c3868357a464f8461d03aa0182c7cebcde841036aea7230ddc7339f1088346',
    recipientKey: katKey.did(),
    keyShare: katShare,
    enc: hex(katEnc),
    expect: { ok: true, sharedSecret: hex(katSecret) },
  })

  for (let i = 1; i <= 3; i++) {
    const recipient = await p256(`kem/${i}/recipient`)
    const ephemeral = await p256(`kem/${i}/ephemeral`)
    const share = ephemeral.did()
    const secret = space.decapsulate(recipient, share)
    // Both sides agree: the ephemeral key against the recipient key gives the
    // same ECDH input as the recipient key against the key share.
    assert.equal(hex(ephemeral.ecdh(recipient.publicKeyBytes())), hex(recipient.ecdh(ephemeral.publicKeyBytes())))
    cases.push({
      name: `fixed-pair-${i}`,
      recipientPrivateKey: hex(seed(`kem/${i}/recipient`)),
      recipientKey: recipient.did(),
      ephemeralPrivateKey: hex(seed(`kem/${i}/ephemeral`)),
      keyShare: share,
      enc: hex(crypto.parseDidKey(share).keyBytes),
      expect: { ok: true, sharedSecret: hex(secret) },
    })
  }

  const recipient = await p256('kem/1/recipient')
  const rejects = [
    { name: 'key-share-secp256k1', keyShare: (await k256('kem/k256')).did() },
    { name: 'key-share-not-did-key', keyShare: 'did:key:nope' },
    { name: 'key-share-did-web', keyShare: 'did:web:example.com' },
  ]
  for (const r of rejects) {
    cases.push({
      name: r.name,
      recipientPrivateKey: hex(seed('kem/1/recipient')),
      recipientKey: recipient.did(),
      keyShare: r.keyShare,
      expect: await outcome(() => {
        space.decapsulate(recipient, r.keyShare)
      }),
    })
  }
  return { cases }
}

// ---- mac.json ----

// Headers from {name: value | [value, ...]}, with repeated fields appended as a
// server would receive them.
function fetchHeaders(obj) {
  const h = new Headers()
  for (const [k, v] of Object.entries(obj)) {
    for (const x of Array.isArray(v) ? v : [v]) h.append(k, x)
  }
  return h
}

// Rewrites the label of a signature in signature-input and signature.
const relabel = (headers, label) => ({
  ...headers,
  'signature-input': headers['signature-input'].replace(/^mac=/, `${label}=`),
  signature: headers.signature.replace(/^mac=/, `${label}=`),
})

// A host response whose covered header is `header` verbatim, with a correct MAC
// over its re-serialized form under the request's signature parameters.
function macOverHeader(base, header, profile = space.COMMIT_MAC_PROFILE) {
  const signatureParams = base['signature-input'].slice('mac='.length)
  let covered = header
  try {
    covered = sf.serializeDictionary(sf.parseDictionary(header))
  } catch {
    // An unparseable header gets a MAC over its raw text.
  }
  const macBase = httpSig.signatureBase([[profile, new Map([['sf', true]])]], [covered], signatureParams)
  return { ...base, [profile]: header, signature: `mac=:${b64(crypto.hmacSha256(sharedSecret, macBase))}:` }
}

// A host response whose MAC uses the given signature parameters verbatim.
function commitHeadersWithParams(signatureParams, c = commit) {
  return space.createCommitMacHeaders(c, { label: 'mac', keyShare, signatureParams, sharedSecret }).headers
}

async function macVectors() {
  const otherShare = (await p256('kem/other-ephemeral')).did()
  const requests = [space.COMMIT_MAC_PROFILE, space.RECORD_MAC_PROFILE].map((profile) => ({
    profile,
    keyShare,
    header: space.formatMacRequest(profile, keyShare),
  }))
  for (const r of requests) {
    assert.equal(space.parseMacRequest(r.header, r.profile).keyShare, keyShare)
  }

  const base = commitHeaders()
  const tag = space.COMMIT_MAC_PROFILE
  const dataText = base['atproto-space-commit'].match(/data=:([^:]*):/)[1]
  const withData = (text) => base['atproto-space-commit'].replace(/data=:[^:]*:/, `data=:${text}:`)
  // Base64 of the data with the last character bumped within its padding
  // bits: same bytes under a loose decoder.
  const overflowData = (() => {
    const t = dataText.replace(/=+$/, '')
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/'
    const last = alphabet.indexOf(t.at(-1))
    return `${t.slice(0, -1)}${alphabet[last | 1]}${dataText.slice(t.length)}`
  })()
  const params = (extra = '') => `("atproto-space-commit";sf);keyid="${keyShare}";tag="${tag}"${extra}`
  const commitCases = [
    { name: 'valid', headers: base },
    { name: 'valid-other-label', headers: relabel(base, 'm2') },
    {
      name: 'valid-header-whitespace',
      note: 'The MAC covers the re-serialized dictionary, so optional whitespace does not matter.',
      headers: { ...base, 'atproto-space-commit': base['atproto-space-commit'].replaceAll(', ', ',   ') },
    },
    { name: 'valid-alg-param', headers: commitHeadersWithParams(params(';alg="hmac-sha256"')) },
    { name: 'valid-created-param', headers: commitHeadersWithParams(params(';created=1795000000')) },
    { name: 'wrong-secret', headers: base, secret: otherSecret },
    {
      name: 'reordered-members',
      headers: {
        ...base,
        'atproto-space-commit': (() => {
          const parts = base['atproto-space-commit'].split(', ')
          return [parts[1], parts[0], ...parts.slice(2)].join(', ')
        })(),
      },
    },
    {
      name: 'tampered-data',
      headers: {
        ...base,
        'atproto-space-commit': base['atproto-space-commit'].replace(
          /data=:[^:]*:/,
          `data=:${b64(sha256(utf8('tampered')))}:`,
        ),
      },
    },
    { name: 'mac-over-other-rev', headers: commitHeaders({ ...commit, rev: OTHER_REV }) },
    { name: 'commit-for-other-repo', headers: base, commit: { ...commit, repo: 'did:example:carol' } },
    { name: 'request-for-other-repo', headers: base, repo: 'did:example:carol' },
    { name: 'request-for-other-space', headers: base, space: `at:space/${AUTHORITY}/network.atmail.mailbox/other` },
    { name: 'commit-version-2', headers: commitHeaders({ ...commit, ver: 2 }), commit: { ...commit, ver: 2 } },
    { name: 'keyid-other-share', headers: commitHeadersWithParams(params().replace(keyShare, otherShare)) },
    { name: 'alg-not-hmac', headers: commitHeadersWithParams(params(';alg="ecdsa-p256-sha256"')) },
    {
      name: 'extra-component',
      headers: commitHeadersWithParams(params().replace('("atproto-space-commit";sf)', '("atproto-space-commit";sf "content-type")')),
    },
    {
      name: 'component-without-sf',
      headers: commitHeadersWithParams(params().replace('("atproto-space-commit";sf)', '("atproto-space-commit")')),
    },
    {
      name: 'duplicate-tag',
      headers: {
        ...base,
        'signature-input': `${base['signature-input']}, m2=${base['signature-input'].slice('mac='.length)}`,
        signature: `${base.signature}, m2=${base.signature.slice('mac='.length)}`,
      },
    },
    { name: 'missing-signature', headers: { ...base, signature: undefined } },
    { name: 'missing-covered-header', headers: { ...base, 'atproto-space-commit': undefined } },
    { name: 'signature-with-params', headers: { ...base, signature: `${base.signature};x=1` } },
    { name: 'signature-not-bytes', headers: { ...base, signature: 'mac="abc"' } },
    { name: 'covered-header-malformed', headers: { ...base, 'atproto-space-commit': 'ver=1, repo="unterminated' } },
    { name: 'data-not-bytes', headers: macOverHeader(base, base['atproto-space-commit'].replace(/data=:[^:]*:/, 'data="abc"')) },
    // How the byte sequence text decodes (lex-data fromBase64).
    { name: 'data-unpadded', headers: macOverHeader(base, withData(dataText.replace(/=+$/, ''))) },
    { name: 'data-overflow-bits', note: 'The last character carries nonzero unused bits.', headers: macOverHeader(base, withData(overflowData)) },
    { name: 'data-extra-padding', headers: macOverHeader(base, withData(`${dataText.replace(/=+$/, '')}==`)) },
    { name: 'data-padding-in-middle', headers: macOverHeader(base, withData(`AAAA=AAA${dataText.slice(8)}`)) },
    {
      name: 'data-dangling-char',
      note: 'A final chunk of one character holds no whole byte.',
      headers: macOverHeader(base, withData(`${dataText.replace(/=+$/, '')}AA`)),
    },
    { name: 'data-31-bytes', headers: macOverHeader(base, withData(b64(commit.data.subarray(0, 31)))) },
    { name: 'data-number', headers: macOverHeader(base, base['atproto-space-commit'].replace(/data=:[^:]*:/, 'data=1')) },
    { name: 'ver-decimal', note: 'ver=1.0 parses as the number 1.', headers: macOverHeader(base, base['atproto-space-commit'].replace('ver=1', 'ver=1.0')) },
    { name: 'ver-string', headers: macOverHeader(base, base['atproto-space-commit'].replace('ver=1', 'ver="1"')) },
    { name: 'repo-token', headers: macOverHeader(base, base['atproto-space-commit'].replace(`repo="${WRITER}"`, `repo=${WRITER}`)) },
    { name: 'member-inner-list', headers: macOverHeader(base, base['atproto-space-commit'].replace('ver=1', 'ver=(1)')) },
    { name: 'header-repeated', note: 'Headers.get joins repeated fields with ", ".', headers: base, repeat: { 'atproto-space-commit': base['atproto-space-commit'].split(', ') } },
    { name: 'signature-unpadded', headers: { ...base, signature: base.signature.replace(/=+:$/, ':') } },
    { name: 'signature-bad-base64', headers: { ...base, signature: base.signature.replace(/:([^:]*):$/, ':$1A:') } },
    { name: 'signature-truncated', headers: { ...base, signature: `mac=:${b64(Buffer.from(base.signature.slice(5, -1), 'base64').subarray(0, 31))}:` } },
    { name: 'tag-as-token', headers: commitHeadersWithParams(params().replace(`tag="${tag}"`, `tag=${tag}`)) },
    { name: 'keyid-as-token', headers: commitHeadersWithParams(params().replace(`keyid="${keyShare}"`, `keyid=${keyShare}`)) },
  ]

  const commitOut = []
  for (const c of commitCases) {
    const subject = c.commit ?? commit
    const headers = { ...Object.fromEntries(Object.entries(c.headers).filter(([, v]) => v !== undefined)), ...c.repeat }
    const secret = c.secret ?? sharedSecret
    const request = { space: c.space ?? SPACE, repo: c.repo ?? WRITER }
    commitOut.push({
      name: c.name,
      ...(c.note ? { note: c.note } : {}),
      commit: commitJSON(subject),
      request,
      keyShare,
      sharedSecret: hex(secret),
      headers,
      expect: await outcome(() => {
        space.verifyCommit(subject, { ...request, keyShare, sharedSecret: secret, headers: fetchHeaders(headers) })
      }),
    })
  }

  // Records: the delivery from records/delivery.json at its mail key.
  const rec = records.find((r) => r.rkey === mailKey)
  const uri = `${SPACE}/${WRITER}/${rec.collection}/${rec.rkey}`
  const recordHeaders = (u = uri, cid = rec.cid, opts) =>
    macHeaders(space.RECORD_MAC_PROFILE, (p) => space.createRecordMacHeaders(u, cid, p), opts)
  const rbase = recordHeaders()
  const otherCid = records.find((r) => r.rkey !== mailKey).cid
  const rawCid = await lexData.cidForRawBytes(rec.bytes)
  const record = { uri, cid: rec.cid.toString(), value: rec.json }
  const changed = structuredClone(rec.json)
  changed.envelope.contents.subject = 'Changed'
  const recordCases = [
    { name: 'valid', headers: rbase },
    {
      name: 'valid-header-no-space',
      headers: { ...rbase, 'atproto-space-record': rbase['atproto-space-record'].replace(', ', ',') },
    },
    { name: 'wrong-secret', headers: rbase, secret: otherSecret },
    { name: 'request-for-other-uri', headers: rbase, requestUri: `${SPACE}/${WRITER}/${rec.collection}/3mbcq3p7ad499` },
    { name: 'value-does-not-match-cid', headers: rbase, record: { ...record, value: changed } },
    { name: 'malformed-cid', headers: rbase, record: { ...record, cid: 'nope' } },
    { name: 'raw-cid', headers: recordHeaders(uri, rawCid), record: { ...record, cid: rawCid.toString() } },
    { name: 'mac-over-other-cid', headers: recordHeaders(uri, otherCid) },
    { name: 'mac-over-other-uri', headers: recordHeaders(`${SPACE}/${WRITER}/${rec.collection}/3mbcq3p7ad499`) },
    { name: 'commit-profile-mac', headers: commitHeaders() },
    { name: 'cid-base58btc', note: 'CID.parse reads base58btc; the MAC names the canonical base32 form.', headers: rbase, record: { ...record, cid: rec.cid.toString(base58btc) } },
    { name: 'cid-base32-upper', headers: rbase, record: { ...record, cid: rec.cid.toString(base32upper) } },
    { name: 'mac-over-base58btc-cid', headers: macOverHeader(rbase, `uri="${uri}", cid="${rec.cid.toString(base58btc)}"`, space.RECORD_MAC_PROFILE) },
    { name: 'cid-header-token', headers: macOverHeader(rbase, `uri="${uri}", cid=${rec.cid.toString()}`, space.RECORD_MAC_PROFILE) },
  ]
  const recordOut = []
  for (const c of recordCases) {
    const secret = c.secret ?? sharedSecret
    const subject = c.record ?? record
    const requestUri = c.requestUri ?? uri
    recordOut.push({
      name: c.name,
      requestUri,
      record: subject,
      keyShare,
      sharedSecret: hex(secret),
      headers: c.headers,
      expect: await outcome(() =>
        space.verifyRecord(
          { ...subject, value: toLex(subject.value) },
          { uri: requestUri, keyShare, sharedSecret: secret, headers: new Headers(c.headers) },
        ),
      ),
    })
  }
  return { requests, commit: commitOut, record: recordOut }
}

// ---- token.json ----

const ISSUED_AT = 1795000000
const credentialKey = await p256('credential/holder')
const issuerKey = await p256('credential/issuer')

async function signJWT(header, payload, { rawHeader, rawPayload } = {}) {
  const h = rawHeader ?? b64url(utf8(JSON.stringify(header)))
  const p = rawPayload ?? b64url(utf8(JSON.stringify(payload)))
  const sig = await issuerKey.sign(utf8(`${h}.${p}`))
  return `${h}.${p}.${b64url(sig)}`
}

const credentialHeader = { alg: 'ES256', typ: space.SPACE_CREDENTIAL_TYP, kid: '#atproto' }
const credentialPayload = {
  iss: AUTHORITY,
  sub: SPACE,
  cnf: { kid: credentialKey.did() },
  iat: ISSUED_AT,
  exp: ISSUED_AT + 600,
  jti: '00112233445566778899aabbccddeeff',
}
const validCredential = await signJWT(credentialHeader, credentialPayload)

async function tokenVectors() {
  const without = (obj, key) => Object.fromEntries(Object.entries(obj).filter(([k]) => k !== key))
  const H = credentialHeader
  const P = credentialPayload
  const cases = [
    { name: 'valid', token: validCredential },
    { name: 'valid-max-lifetime', header: H, payload: { ...P, exp: ISSUED_AT + 3600 } },
    { name: 'valid-with-aud', header: H, payload: { ...P, aud: 'did:example:bob#atproto_pds' } },
    { name: 'two-parts', token: validCredential.split('.').slice(0, 2).join('.') },
    { name: 'four-parts', token: `${validCredential}.x` },
    { name: 'header-not-json', rawHeader: b64url(utf8('not json')), payload: P },
    { name: 'delegation-typ', header: { ...H, typ: space.DELEGATION_TOKEN_TYP }, payload: P },
    { name: 'missing-typ', header: without(H, 'typ'), payload: P },
    { name: 'missing-alg', header: without(H, 'alg'), payload: P },
    { name: 'empty-alg', header: { ...H, alg: '' }, payload: P },
    { name: 'missing-kid', header: without(H, 'kid'), payload: P },
    { name: 'wrong-kid', header: { ...H, kid: '#atproto_kem' }, payload: P },
    { name: 'missing-iss', header: H, payload: without(P, 'iss') },
    { name: 'missing-sub', header: H, payload: without(P, 'sub') },
    { name: 'missing-exp', header: H, payload: without(P, 'exp') },
    { name: 'string-exp', header: H, payload: { ...P, exp: String(P.exp) } },
    { name: 'missing-cnf', header: H, payload: without(P, 'cnf') },
    { name: 'cnf-kid-not-did', header: H, payload: { ...P, cnf: { kid: 'not-a-did' } } },
    { name: 'missing-jti', header: H, payload: without(P, 'jti') },
    { name: 'empty-jti', header: H, payload: { ...P, jti: '' } },
    { name: 'missing-iat', header: H, payload: without(P, 'iat') },
    { name: 'exp-equals-iat', header: H, payload: { ...P, exp: P.iat } },
    { name: 'lifetime-over-max', header: H, payload: { ...P, exp: P.iat + 3601 } },
    // JavaScript semantics: truthiness, number types, base64url forms, and the
    // signature part, which upstream decodes last.
    { name: 'iss-number', header: H, payload: { ...P, iss: 5 } },
    { name: 'iss-zero', header: H, payload: { ...P, iss: 0 } },
    { name: 'iss-false', header: H, payload: { ...P, iss: false } },
    { name: 'sub-empty', header: H, payload: { ...P, sub: '' } },
    { name: 'fractional-exp', header: H, payload: { ...P, exp: P.exp + 0.5 } },
    { name: 'iat-string', header: H, payload: { ...P, iat: String(P.iat) } },
    { name: 'jti-number', header: H, payload: { ...P, jti: 7 } },
    { name: 'cnf-string', header: H, payload: { ...P, cnf: credentialKey.did() } },
    { name: 'alg-number', header: { ...H, alg: 1 }, payload: P },
    { name: 'kid-number', header: { ...H, kid: 1 }, payload: P },
    { name: 'payload-array', token: `${b64url(utf8(JSON.stringify(H)))}.${b64url(utf8('[1]'))}.c2ln` },
    { name: 'payload-null', token: `${b64url(utf8(JSON.stringify(H)))}.${b64url(utf8('null'))}.c2ln` },
    { name: 'payload-string', token: `${b64url(utf8(JSON.stringify(H)))}.${b64url(utf8('"x"'))}.c2ln` },
    { name: 'header-bom', token: `${b64url(concat(Uint8Array.of(0xef, 0xbb, 0xbf), utf8(JSON.stringify(H))))}.${b64url(utf8(JSON.stringify(P)))}.c2ln` },
    { name: 'parts-padded', token: validCredential.split('.').map((x) => x.padEnd(Math.ceil(x.length / 4) * 4, '=')).join('.') },
    { name: 'header-over-padded', token: `${validCredential.split('.')[0]}====.${validCredential.split('.').slice(1).join('.')}` },
    { name: 'header-std-alphabet', token: `${Buffer.from(JSON.stringify({ ...H, x: '\u00fb\u00ff' })).toString('base64').replace(/=+$/, '')}.${b64url(utf8(JSON.stringify(P)))}.c2ln` },
    { name: 'signature-empty', token: `${validCredential.split('.').slice(0, 2).join('.')}.` },
    { name: 'signature-one-char', token: `${validCredential.split('.').slice(0, 2).join('.')}.x` },
    { name: 'signature-std-alphabet', token: `${validCredential.split('.').slice(0, 2).join('.')}.ab+/` },
  ]
  const out = []
  for (const c of cases) {
    const token = c.token ?? (await signJWT(c.header, c.payload, { rawHeader: c.rawHeader }))
    out.push({
      name: c.name,
      token,
      expect: await outcome(() => {
        const { payload, sig } = space.parseSpaceToken('credential', token)
        return { iss: payload.iss, sub: payload.sub, iat: payload.iat, exp: payload.exp, jti: payload.jti, cnfKid: payload.cnf.kid, sig: hex(sig) }
      }),
    })
  }
  return { issuerKey: issuerKey.did(), cases: out }
}

// ---- httpsig.json ----

const P256_ORDER = 0xffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551n

async function httpsigVectors() {
  const authorization = `Atproto-Space-Credential ${validCredential}`
  // The audience is the bare DID of the repo read (the space authority for
  // listWriters). The PDS requires a DID and compares it with the request.
  const audience = WRITER
  const { headers } = await space.createSpaceSigHeaders({ authorization, audience, keypair: credentialKey })
  const signatureInput = headers['signature-input'].slice('sig='.length)
  const components = [
    ['authorization', new Map()],
    ['atproto-space-audience', new Map()],
  ]
  const signatureBase = new TextDecoder().decode(httpSig.signatureBase(components, [authorization, audience], signatureInput))

  // A signature under custom signature parameters, signed like upstream.
  const withParams = async (params, values = [authorization, audience], comps = components, key = credentialKey) => {
    const sig = await key.sign(httpSig.signatureBase(comps, values, params))
    return { ...headers, 'signature-input': `sig=${params}`, signature: `sig=:${b64(sig)}:` }
  }
  const rawSig = Buffer.from(headers.signature.slice('sig=:'.length, -1), 'base64')
  const s = BigInt(`0x${hex(rawSig.subarray(32))}`)
  const highS = concat(rawSig.subarray(0, 32), fromHex((P256_ORDER - s).toString(16).padStart(64, '0')))
  const otherKey = await p256('credential/other')
  const tag = 'tag="atproto-space-credential"'
  const comps = '("authorization" "atproto-space-audience")'

  const cases = [
    { name: 'valid', headers },
    { name: 'valid-other-label', headers: { ...headers, 'signature-input': headers['signature-input'].replace(/^sig=/, 's1='), signature: headers.signature.replace(/^sig=/, 's1=') } },
    { name: 'valid-high-s', note: 'Upstream verifies with allowMalleableSig.', headers: { ...headers, signature: `sig=:${b64(highS)}:` } },
    { name: 'valid-alg-param', headers: await withParams(`${comps};${tag};alg="ecdsa-p256-sha256"`) },
    { name: 'valid-keyid-param', headers: await withParams(`${comps};${tag};keyid="${credentialKey.did()}"`) },
    { name: 'valid-created-param', headers: await withParams(`${comps};created=1795000000;${tag}`) },
    { name: 'other-key', headers, keyId: otherKey.did() },
    { name: 'secp256k1-key', headers, keyId: (await k256('credential/k256')).did() },
    { name: 'signed-by-other-key', headers: await withParams(signatureInput, undefined, undefined, otherKey) },
    { name: 'tampered-audience', headers: { ...headers, 'atproto-space-audience': 'did:example:carol' } },
    { name: 'tampered-authorization', headers: { ...headers, authorization: `${authorization}x` } },
    { name: 'missing-audience', headers: { ...headers, 'atproto-space-audience': undefined } },
    { name: 'missing-authorization', headers: { ...headers, authorization: undefined } },
    { name: 'missing-signature', headers: { ...headers, signature: undefined } },
    { name: 'short-signature', headers: { ...headers, signature: `sig=:${b64(rawSig.subarray(0, 63))}:` } },
    { name: 'alg-hmac', headers: await withParams(`${comps};${tag};alg="hmac-sha256"`) },
    { name: 'keyid-other-key', headers: await withParams(`${comps};${tag};keyid="${otherKey.did()}"`) },
    {
      name: 'components-reordered',
      headers: await withParams(
        `("atproto-space-audience" "authorization");${tag}`,
        [audience, authorization],
        [components[1], components[0]],
      ),
    },
    { name: 'wrong-tag', headers: await withParams(`${comps};tag="atproto-space-other"`) },
  ]
  const out = []
  for (const c of cases) {
    const h = Object.fromEntries(Object.entries(c.headers).filter(([, v]) => v !== undefined))
    const keyId = c.keyId ?? credentialKey.did()
    out.push({
      name: c.name,
      ...(c.note ? { note: c.note } : {}),
      keyId,
      headers: h,
      expect: await outcome(() => space.verifyCredentialSig(h, keyId)),
    })
  }
  return {
    credentialPrivateKey: hex(seed('credential/holder')),
    credentialKey: credentialKey.did(),
    authorization,
    audience,
    signatureInput,
    signatureBase,
    cases: out,
  }
}

// ---- star.json ----

// Unsigned LEB128. `extra` appends redundant zero groups, which is legal LEB128
// but not the shortest form STAR requires.
function varint(n, extra = 0) {
  const out = []
  while (n >= 0x80) {
    out.push((n & 0x7f) | 0x80)
    n = Math.floor(n / 128)
  }
  out.push(n)
  for (let i = 0; i < extra; i++) {
    out[out.length - 1] |= 0x80
    out.push(0)
  }
  return Uint8Array.from(out)
}

const STAR_MAGIC = Uint8Array.of(0x2a, 0x6c, 0x01, 0x00)

function star({ meta, pairs, magic = STAR_MAGIC, metaPad = 0, end = true, trailing }) {
  const parts = [magic, varint(meta.length, metaPad), meta]
  for (const p of pairs) {
    parts.push(Uint8Array.of(p.control ?? 0x01), varint(p.key.length, p.keyPad ?? 0), p.key)
    if (p.valueLength !== undefined) {
      parts.push(varint(p.valueLength))
    } else {
      parts.push(varint(p.value.length), p.value)
    }
  }
  if (end) parts.push(Uint8Array.of(0x00))
  if (trailing) parts.push(trailing)
  return concat(...parts)
}

// Minimal CBOR for a map of text keys in the given order, to build metadata that
// is not canonical DRISL.
function cborHead(major, n) {
  if (n < 24) return Uint8Array.of((major << 5) | n)
  if (n < 0x100) return Uint8Array.of((major << 5) | 24, n)
  if (n < 0x10000) return Uint8Array.of((major << 5) | 25, n >> 8, n & 0xff)
  return Uint8Array.of((major << 5) | 26, n >>> 24, (n >> 16) & 0xff, (n >> 8) & 0xff, n & 0xff)
}
function cborValue(v) {
  if (typeof v === 'number') return cborHead(0, v)
  if (typeof v === 'string') return concat(cborHead(3, utf8(v).length), utf8(v))
  if (v instanceof Uint8Array) return concat(cborHead(2, v.length), v)
  throw new Error(`unsupported CBOR value: ${v}`)
}
const cborMap = (entries) => concat(cborHead(5, entries.length), ...entries.flatMap(([k, v]) => [cborValue(k), cborValue(v)]))

async function starVectors() {
  const collect = async (gen) => {
    const chunks = []
    for await (const c of gen) chunks.push(c)
    return concat(...chunks)
  }
  const meta = { $type: 'atproto-space-repo', ...commit }
  const metaBytes = cbor.encode(meta)
  const pairs = records.map((r) => ({ key: utf8(`${r.collection}/${r.rkey}`), value: r.bytes }))
  const valid = star({ meta: metaBytes, pairs })
  assert.equal(hex(valid), hex(await collect(space.writeRepoStar(commit, records))), 'local STAR writer differs from upstream')

  // Canonical DRISL map order is by key length, then bytewise.
  const metaEntries = Object.entries(meta).sort(([a], [b]) => a.length - b.length || (a < b ? -1 : 1))
  assert.equal(hex(cborMap(metaEntries)), hex(metaBytes), 'local CBOR writer differs from upstream')
  const withMeta = (m) => star({ meta: cbor.encode({ ...meta, ...m }), pairs })
  const emptyCommit = new space.RepoCommit().toCommit(ctx)
  const emptyMeta = cbor.encode({ $type: 'atproto-space-repo', ...emptyCommit })
  const onePair = (p) => star({ meta: metaBytes, pairs: [p] })
  const nonMinimalVer = Buffer.from(metaBytes)
  const verAt = nonMinimalVer.indexOf(Buffer.from([0x63, 0x76, 0x65, 0x72, 0x01]))
  assert.ok(verAt >= 0)
  const nonMinimalMeta = concat(metaBytes.subarray(0, verAt + 4), Uint8Array.of(0x18, 0x01), metaBytes.subarray(verAt + 5))

  const cases = [
    { name: 'valid', archive: valid },
    { name: 'valid-empty', archive: star({ meta: emptyMeta, pairs: [] }), commit: emptyCommit },
    { name: 'bad-magic', archive: star({ meta: metaBytes, pairs, magic: Uint8Array.of(0x2a, 0x6c, 0x02, 0x00) }) },
    { name: 'meta-length-not-minimal', archive: star({ meta: metaBytes, pairs, metaPad: 1 }) },
    { name: 'key-length-not-minimal', archive: star({ meta: metaBytes, pairs: [{ ...pairs[0], keyPad: 1 }, ...pairs.slice(1)] }) },
    { name: 'varint-too-long', archive: concat(STAR_MAGIC, Uint8Array.of(0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01)) },
    { name: 'invalid-control-byte', archive: star({ meta: metaBytes, pairs: [{ ...pairs[0], control: 0x02 }] }) },
    { name: 'trailing-bytes', archive: star({ meta: metaBytes, pairs, trailing: Uint8Array.of(0x00) }) },
    { name: 'missing-end', archive: star({ meta: metaBytes, pairs, end: false }) },
    { name: 'truncated-value', archive: valid.subarray(0, valid.length - 4) },
    { name: 'meta-not-minimal-integer', archive: star({ meta: nonMinimalMeta, pairs }) },
    { name: 'meta-keys-unsorted', archive: star({ meta: cborMap([...metaEntries].reverse()), pairs }) },
    { name: 'meta-not-a-map', archive: star({ meta: cbor.encode('atproto-space-repo'), pairs }) },
    { name: 'meta-other-type', archive: withMeta({ $type: 'atproto-space-meta' }) },
    { name: 'meta-version-2', archive: withMeta({ ver: 2 }) },
    { name: 'meta-rev-not-tid', archive: withMeta({ rev: 'not-a-tid' }) },
    { name: 'meta-over-64k', archive: withMeta({ filler: 'x'.repeat(64 * 1024) }) },
    { name: 'meta-extra-field', archive: withMeta({ extra: 'x' }) },
    { name: 'meta-missing-data', archive: star({ meta: cbor.encode(Object.fromEntries(Object.entries(meta).filter(([k]) => k !== 'data'))), pairs }) },
    { name: 'meta-data-string', archive: withMeta({ data: 'abc' }) },
    { name: 'meta-ver-string', archive: withMeta({ ver: '1' }) },
    { name: 'meta-repo-not-did', archive: withMeta({ repo: 'alice' }) },
    { name: 'meta-space-not-ref', archive: withMeta({ space: 'not-a-space' }) },
    { name: 'meta-type-not-string', archive: withMeta({ $type: 1 }) },
    { name: 'key-over-4k', archive: onePair({ key: utf8(`network.atmail.test/${'x'.repeat(4 * 1024)}`), value: cbor.encode({}) }) },
    {
      name: 'value-over-1m',
      note: 'The frame announces 1 MiB + 1 bytes and the archive ends there. A reader must reject the length before reading.',
      archive: onePair({ key: pairs[0].key, valueLength: 1024 * 1024 + 1 }),
    },
    { name: 'keys-unsorted', archive: star({ meta: metaBytes, pairs: [pairs[1], pairs[0], ...pairs.slice(2)] }) },
    { name: 'key-repeated', archive: star({ meta: metaBytes, pairs: [pairs[0], ...pairs] }) },
    { name: 'key-not-a-path', archive: onePair({ key: utf8('not-a-path'), value: cbor.encode({}) }) },
    { name: 'key-three-segments', archive: onePair({ key: utf8('network.atmail.test/a/b'), value: cbor.encode({}) }) },
    { name: 'key-invalid-rkey', archive: onePair({ key: utf8('network.atmail.test/..'), value: cbor.encode({}) }) },
    { name: 'value-not-cbor', archive: star({ meta: metaBytes, pairs: [{ ...pairs[0], value: Uint8Array.of(0xa1) }, ...pairs.slice(1)] }) },
    { name: 'value-not-a-map', archive: star({ meta: metaBytes, pairs: [{ ...pairs[0], value: cbor.encode('hello') }, ...pairs.slice(1)] }) },
    { name: 'record-missing', archive: star({ meta: metaBytes, pairs: pairs.slice(0, -1) }) },
    {
      name: 'record-extra',
      archive: star({ meta: metaBytes, pairs: [...pairs, { key: utf8('network.atmail.zzz/3mbcq3p7ad404'), value: cbor.encode({ text: 'extra' }) }] }),
    },
    ...(await recordValueCases()),
    {
      name: 'record-value-changed',
      archive: star({ meta: metaBytes, pairs: [...pairs.slice(0, -1), { ...pairs.at(-1), value: cbor.encode({ text: 'changed' }) }] }),
    },
  ]

  // One-record repos whose commit covers a hand-built value, so the only
  // question is whether the value decodes as a record. Upstream decodes with
  // cborg in strict mode and hashes the raw bytes.
  async function recordValueCases() {
    const textKey = (k) => concat(cborHead(3, k.length), utf8(k))
    const hexBytes = (h) => fromHex(h.replaceAll(' ', ''))
    const cidBytes = concat(Uint8Array.of(0x00), records[0].cid.bytes)
    const values = {
      'value-unsorted-keys': hexBytes('a2 6162 01 6161 02'),
      'value-float': hexBytes('a1 6161 fb 3ff8000000000000'),
      'value-float-half': hexBytes('a1 6161 f9 3e00'),
      'value-float64-integral': hexBytes('a1 6161 fb 3ff0000000000000'),
      'value-nan': hexBytes('a1 6161 f9 7e00'),
      'value-non-minimal-int': hexBytes('a1 6161 1801'),
      'value-non-minimal-length': hexBytes('a1 780161 01'),
      'value-indefinite-map': hexBytes('bf 6161 01 ff'),
      'value-indefinite-string': hexBytes('a1 6161 7f 6161 ff'),
      'value-duplicate-key': hexBytes('a2 6161 01 6161 02'),
      'value-int-key': hexBytes('a1 01 02'),
      'value-undefined': hexBytes('a1 6161 f7'),
      'value-null': hexBytes('a1 6161 f6'),
      'value-simple-other': hexBytes('a1 6161 f0'),
      'value-other-tag': hexBytes('a1 6161 c1 1a00000000'),
      'value-cid': concat(hexBytes('a1 6161 d82a'), cborHead(2, cidBytes.length), cidBytes),
      'value-cid-no-prefix': concat(hexBytes('a1 6161 d82a'), cborHead(2, cidBytes.length - 1), cidBytes.subarray(1)),
      'value-bare-cid': concat(hexBytes('d82a'), cborHead(2, cidBytes.length), cidBytes),
      'value-big-uint': hexBytes('a1 6161 1b ffffffffffffffff'),
      'value-big-negative': hexBytes('a1 6161 3b ffffffffffffffff'),
      'value-invalid-utf8': hexBytes('a1 6161 62 c328'),
      'value-invalid-utf8-key': hexBytes('a1 62 c328 01'),
      'value-trailing-bytes': hexBytes('a1 6161 01 00'),
      'value-empty-map': hexBytes('a0'),
      'value-array': hexBytes('81 01'),
      'value-nested': concat(hexBytes('a1'), textKey('a'), hexBytes('a2 6162 82 01 a0 6163 43 010203')),
    }
    const out = []
    for (const [name, value] of Object.entries(values)) {
      const one = { collection: 'network.atmail.test', rkey: '3mbcq3p7ad401', cid: await lexData.cidForCbor(value) }
      const c = space.RepoCommit.fromRecords([one]).toCommit(ctx)
      const metaOne = cbor.encode({ $type: 'atproto-space-repo', ...c })
      out.push({ name, archive: star({ meta: metaOne, pairs: [{ key: utf8(`${one.collection}/${one.rkey}`), value }] }), commit: c })
    }
    return out
  }

  const out = []
  for (const c of cases) {
    const subject = c.commit ?? commit
    const headers = commitHeaders(subject)
    const read = await outcome(async () => {
      const repo = await space.readRepoStar([c.archive])
      const got = []
      for await (const r of repo.records) got.push({ collection: r.collection, rkey: r.rkey, cid: r.cid.toString() })
      return { commit: commitJSON(repo.commit), records: got }
    })
    const verify = await outcome(async () => {
      const result = await space.verifyRepoStarFull([c.archive], { ...ctx, keyShare, sharedSecret, headers: new Headers(headers) })
      return { records: result.records.length }
    })
    out.push({
      name: c.name,
      ...(c.note ? { note: c.note } : {}),
      archive: b64(c.archive),
      headers,
      expect: { read, verify },
    })
  }

  // The same valid archive, requested under another space.
  out.push({
    name: 'valid-archive-other-space-requested',
    archive: b64(valid),
    headers: commitHeaders(),
    request: { space: `at:space/${AUTHORITY}/network.atmail.mailbox/other`, repo: WRITER },
    expect: {
      verify: await outcome(() =>
        space.verifyRepoStarFull([valid], {
          space: `at:space/${AUTHORITY}/network.atmail.mailbox/other`,
          repo: WRITER,
          keyShare,
          sharedSecret,
          headers: new Headers(commitHeaders()),
        }),
      ),
    },
  })

  return {
    request: { space: SPACE, repo: WRITER },
    keyShare,
    sharedSecret: hex(sharedSecret),
    records: records.map((r) => ({ collection: r.collection, rkey: r.rkey, cid: r.cid.toString(), value: r.json })),
    cases: out,
  }
}

// ---- ops.json ----

async function opsVectors() {
  const lthash = []
  const empty = new space.LtHash()
  lthash.push({ name: 'empty', add: [], remove: [], digest: hex(empty.digest()) })
  const kat = new space.LtHash().add('one').add('two')
  lthash.push({ name: 'upstream-kat', add: ['one', 'two'], remove: [], digest: hex(kat.digest()) })
  const back = new space.LtHash().add('one').add('two').remove('one').remove('two')
  assert.ok(back.isEmpty())
  lthash.push({ name: 'add-then-remove', add: ['one', 'two'], remove: ['one', 'two'], digest: hex(back.digest()) })
  const twice = new space.LtHash().add('one').add('one')
  lthash.push({ name: 'add-twice', add: ['one', 'one'], remove: [], digest: hex(twice.digest()), state: b64(twice.state()) })
  const unicode = new space.LtHash().add('network.atmail.test/3mbcq3p7ad401/bafyreié')
  lthash.push({ name: 'non-ascii', add: ['network.atmail.test/3mbcq3p7ad401/bafyreié'], remove: [], digest: hex(unicode.digest()) })

  const cidFor = async (json) => (await space.serializeRecord('network.atmail.test', 'x', toLex(json))).cid
  const snapshot = records.map((r) => ({ collection: r.collection, rkey: r.rkey, cid: r.cid.toString() }))
  const repo = space.RepoCommit.fromRecords(records)
  const v1 = await cidFor({ $type: 'network.atmail.test', text: 'new' })
  const v2 = await cidFor({ $type: 'network.atmail.test', text: 'newer' })
  const updated = records.at(-1)
  const deleted = records[0]
  const ops = [
    { collection: 'network.atmail.test', rkey: '3mbcq3p7ad403', cid: v1, prev: null },
    { collection: 'network.atmail.test', rkey: '3mbcq3p7ad403', cid: v2, prev: v1 },
    { collection: updated.collection, rkey: updated.rkey, cid: v1, prev: updated.cid },
    { collection: deleted.collection, rkey: deleted.rkey, cid: null, prev: deleted.cid },
    { collection: deleted.collection, rkey: deleted.rkey, cid: deleted.cid, prev: null },
  ]
  const steps = []
  for (const op of ops) {
    repo.applyOp(op)
    steps.push({
      collection: op.collection,
      rkey: op.rkey,
      cid: op.cid?.toString() ?? null,
      prev: op.prev?.toString() ?? null,
      digest: hex(repo.setHash.digest()),
    })
  }
  // The final set, rebuilt from scratch, gives the same digest.
  const finalSet = [
    { collection: 'network.atmail.test', rkey: '3mbcq3p7ad403', cid: v2 },
    ...records.map((r) => (r === updated ? { ...r, cid: v1 } : r)),
  ]
  assert.equal(hex(space.RepoCommit.fromRecords(finalSet).setHash.digest()), hex(repo.setHash.digest()))
  return {
    lthash,
    snapshot: { records: snapshot, digest: hex(space.RepoCommit.fromRecords(records).setHash.digest()) },
    ops: steps,
    final: { state: b64(repo.setHash.state()), digest: hex(repo.setHash.digest()) },
  }
}

// ---- sf.json ----

// Structured fields as structured-headers 1.0.1 parses and re-serializes them.
// The MAC covers the re-serialized header, so these behaviors are part of the
// wire format, including where the package departs from RFC 9651: byte
// sequences keep their base64 text verbatim, numbers are JS numbers (1.0
// re-serializes as 1), and dates and display strings are not supported.

function sfBare(v) {
  if (typeof v === 'number') return Number.isInteger(v) ? { integer: v } : { decimal: v }
  if (typeof v === 'string') return { string: v }
  if (typeof v === 'boolean') return { boolean: v }
  if (v instanceof sf.Token) return { token: v.toString() }
  if (sf.isByteSequence(v)) return { bytes: v.toBase64() }
  throw new Error(`unknown bare item: ${v}`)
}
const sfParams = (params) => [...params].map(([k, v]) => [k, sfBare(v)])
const sfMember = (m) =>
  sf.isInnerList(m)
    ? { innerList: m[0].map(sfMember), params: sfParams(m[1]) }
    : { item: sfBare(m[0]), params: sfParams(m[1]) }

const SF_INPUTS = {
  dictionary: [
    // Upstream known answers (mac.test.ts, http-signature.test.ts).
    'ver=1, repo="did:example:alice", space="at:space/did:example:space/app.bsky.group/test", rev="3kbcq3p7ad400", data=:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=:',
    'uri="at:space/did:example:space/app.bsky.group/test/did:example:alice/app.bsky.feed.post/3kbcq3p7ad401", cid="bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"',
    'mac=("atproto-space-commit";sf);keyid="did:key:zDnaExample";tag="atproto-space-commit"',
    'mac=("atproto-space-record";sf);keyid="did:key:zDnaExample";tag="atproto-space-record"',
    'sig=("authorization" "atproto-space-audience");tag="atproto-space-credential"',
    'sig=:AAEC:',
    // Whitespace and separators.
    '',
    '   a=1',
    '\ta=1',
    'a=1,b=2',
    'a=1 ,  b=2',
    'a=1,\tb=2',
    'a=1  ',
    'a=1, ',
    'a=1 ;x=2',
    'a=1; x=2',
    // Keys and members.
    'a, b;x=?0',
    'a=?1',
    'a=?0',
    'a=1, b=2, a=3',
    'a=1;x=1;x=2',
    'A=1',
    '*a-b_c.d*=1',
    '1a=1',
    // Numbers.
    'a=007',
    'a=-0',
    'a=1.0',
    'a=1.50',
    'a=-1.250',
    'a=0.001',
    'a=1.',
    'a=1.2345',
    'a=123456789012.123',
    'a=1234567890123.1',
    'a=999999999999999',
    'a=-999999999999999',
    'a=1000000000000000',
    'a=-',
    'a=-a',
    // Strings.
    'a="x\\"y\\\\z"',
    'a="\\n"',
    'a="unterminated',
    'a="tab\there"',
    'a="café"',
    'a=""',
    // Tokens.
    'a=tok:en/x',
    'a=*tok',
    "a=t!#$%&'*+-.^_`|~0",
    'a=did:example:alice',
    // Byte sequences.
    'a=:aGVsbG8=:',
    'a=:aGVsbG8:',
    'a=:aGVs=bG8:',
    'a=::',
    'a=:a-b:',
    'a=:abc',
    // Booleans and unsupported types.
    'a=?2',
    'a=?',
    'a=@1700000000',
    'a=%"x"',
    // Inner lists.
    'a=(1 2);p',
    'a=()',
    'a=(  1   2  )',
    'a=(1,2)',
    'a=(1',
    'a=(1)(2)',
    'a=("x";y=1 z);w=?0',
    // Parameters.
    'a=1;b',
    'a=1;b=?1',
    'a=1;B=2',
    'a=1;b=(1)',
  ],
  list: ['1, 2', '(a b), c', '', 'a,', 'a, (1 2);x, "s"', '  1'],
  item: ['  "x"  ', '1 2', 'tok;p=1', '', ':AAEC:;x'],
}

function sfVectors() {
  const parse = { dictionary: sf.parseDictionary, list: sf.parseList, item: sf.parseItem }
  const cases = []
  for (const [kind, inputs] of Object.entries(SF_INPUTS)) {
    for (const input of inputs) {
      let expect
      try {
        const value = parse[kind](input)
        if (kind === 'dictionary') {
          expect = { ok: true, value: [...value].map(([k, m]) => [k, sfMember(m)]), serialized: sf.serializeDictionary(value) }
        } else if (kind === 'list') {
          expect = { ok: true, value: value.map(sfMember), serialized: sf.serializeList(value) }
        } else {
          expect = { ok: true, value: sfMember(value), serialized: sf.serializeItem(value) }
        }
      } catch (err) {
        expect = { ok: false, error: err.constructor.name, message: err.message }
      }
      cases.push({ kind, input, expect })
    }
  }
  return { cases }
}

// ---- Output ----

const FORMAT = {
  revision: PINNED_REVISION,
  bytes: 'Keys, secrets, and digests are lowercase hex. Archives and LtHash states are padded base64.',
  expect: 'Each expect is the upstream result: {ok: true, ...} or {ok: false, error, message}.',
}

async function generate() {
  return {
    'kem.json': await kemVectors(),
    'mac.json': await macVectors(),
    'token.json': await tokenVectors(),
    'httpsig.json': await httpsigVectors(),
    'star.json': await starVectors(),
    'ops.json': await opsVectors(),
    'sf.json': sfVectors(),
  }
}

const serialize = (body) => `${JSON.stringify({ format: FORMAT, ...body }, null, 2)}\n`

// ---- Verify values from another implementation ----

// The file holds any of:
//   httpsig:    [{name, keyId, headers}]                       verifyCredentialSig must pass
//   kem:        [{name, recipientPrivateKey, keyShare, sharedSecret}]  decapsulate must match
//   macRequest: [{name, profile, keyShare, header}]            parseMacRequest and formatMacRequest must match
async function verify(file) {
  const input = JSON.parse(await readFile(file, 'utf8'))
  const failures = []
  let count = 0
  const check = async (section, item, fn) => {
    count++
    try {
      await fn()
    } catch (err) {
      failures.push(`${section}/${item.name}: ${err.message}`)
    }
  }
  // Each implementation package writes the sections it produces. A file needs
  // at least one, and every section present must be a non-empty array.
  const sections = ['httpsig', 'kem', 'macRequest']
  for (const key of Object.keys(input)) {
    if (!sections.includes(key)) failures.push(`${key}: unknown section`)
    else if (!Array.isArray(input[key]) || input[key].length === 0) failures.push(`${key}: empty`)
  }
  if (!sections.some((key) => key in input)) failures.push('no sections')
  for (const item of input.httpsig ?? []) {
    await check('httpsig', item, () => space.verifyCredentialSig(item.headers, item.keyId))
  }
  for (const item of input.kem ?? []) {
    await check('kem', item, async () => {
      const recipient = await crypto.P256Keypair.import(fromHex(item.recipientPrivateKey))
      assert.equal(hex(space.decapsulate(recipient, item.keyShare)), item.sharedSecret, 'shared secret differs')
    })
  }
  for (const item of input.macRequest ?? []) {
    await check('macRequest', item, () => {
      const parsed = space.parseMacRequest(item.header, item.profile)
      assert.ok(parsed, 'no request for the profile')
      assert.equal(parsed.keyShare, item.keyShare, 'key share differs')
      assert.equal(item.header, space.formatMacRequest(item.profile, item.keyShare), 'header differs from upstream')
    })
  }
  for (const f of failures) console.error(`FAIL ${f}`)
  const failedValues = failures.filter((f) => f.includes('/')).length
  console.log(`${count - failedValues}/${count} values verified`)
  return failures.length === 0
}

// ---- Main ----

if (mode === '--verify') {
  process.exit((await verify(path.resolve(args[2]))) ? 0 : 1)
}

const files = await generate()

if (mode === '--check') {
  let stale = 0
  for (const [name, body] of Object.entries(files)) {
    const want = serialize(body)
    const have = await readFile(path.join(outDir, name), 'utf8').catch(() => '')
    if (have !== want) {
      console.error(`${name} is stale`)
      stale++
    }
  }
  if (stale) process.exit(1)
  console.log(`${Object.keys(files).length} files match`)
} else {
  await mkdir(outDir, { recursive: true })
  for (const [name, body] of Object.entries(files)) {
    await writeFile(path.join(outDir, name), serialize(body))
  }
  const counts = Object.entries(files).map(([name, body]) => {
    const n = (body.cases ?? []).length + (body.commit ?? []).length + (body.record ?? []).length + (body.ops ?? []).length
    return `${name} ${n}`
  })
  console.log(`wrote ${outDir}: ${counts.join(', ')}`)
}
