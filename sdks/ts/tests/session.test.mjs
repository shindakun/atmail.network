import assert from 'node:assert/strict'
import { test } from 'node:test'
import * as sdk from '../dist/index.js'
import { getClientAdapter } from '../dist/internal/client.js'

const alice = 'did:web:alice.test'
const config = {
  mailbox: `at:space/${alice}/network.atmail.mailbox/self`,
  store: `at:space/${alice}/network.atmail.store/self`,
}
const json = (body, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  })
const code = (value) => (error) =>
  error instanceof sdk.AtmailError && error.code === value

test('the public constructor takes a logged-in session and validates space ownership', () => {
  const session = {
    did: alice,
    async fetchHandler() {
      throw new Error('No IO during construction')
    },
  }
  assert(new sdk.AtmailClient({ session, ...config }))

  for (const invalid of [
    undefined,
    {},
    { did: alice },
    { ...session, did: undefined },
  ]) {
    assert.throws(
      () => new sdk.AtmailClient({ session: invalid, ...config }),
      code('InvalidSession'),
    )
  }

  assert.throws(
    () =>
      new sdk.AtmailClient({
        session: { ...session, did: 'did:web:bob.test' },
        ...config,
      }),
    code('InvalidStore'),
  )
  assert.throws(
    () => new sdk.AtmailClient({ session, ...config, mailbox: config.store }),
    code('InvalidMailboxType'),
  )
})

test('the built-in connection uses a bound session method and only relative authenticated paths', async () => {
  const calls = []
  const session = {
    did: alice,
    async fetchHandler(path, init) {
      assert.equal(this, session)
      assert(path.startsWith('/xrpc/'))
      assert.equal(new Headers(init.headers).get('authorization'), null)
      assert.equal(init.redirect, 'error')
      assert(init.signal instanceof AbortSignal)
      calls.push({ path, body: JSON.parse(init.body) })

      return json({})
    },
  }
  const client = new sdk.AtmailClient({ session, ...config })
  const draft = await client.drafts.create({
    text: 'Session handles authentication',
  })
  assert.equal(calls.length, 1)
  assert.equal(calls[0].path, '/xrpc/com.atproto.space.applyWrites')
  assert.equal(calls[0].body.repo, alice)
  assert.equal(calls[0].body.space, config.store)
  assert.equal(
    calls[0].body.writes[0].value.contents.body.text,
    'Session handles authentication',
  )
  await assert.rejects(
    draft.update({ text: 'CAS is still unavailable' }),
    sdk.SpacesCasUnavailableError,
  )
  assert.equal(calls.length, 1)
  await assert.rejects(
    getClientAdapter(client).network.response(
      new URL('https://other.test/xrpc/method'),
      {},
      true,
    ),
    code('InvalidSessionRequest'),
  )
  assert.equal(calls.length, 1)
})

test('a switched or logged-out session cannot write using a previously constructed client', async () => {
  let calls = 0
  const session = {
    did: alice,
    async fetchHandler() {
      calls++

      return json({})
    },
  }
  const client = new sdk.AtmailClient({ session, ...config })
  await client.labels.create('Before logout')
  assert.equal(calls, 1)

  for (const did of ['did:web:bob.test', undefined]) {
    session.did = did
    await assert.rejects(
      client.labels.create('After account change'),
      code('SessionChanged'),
    )
    await assert.rejects(
      client.send({ to: ['did:web:bob.test'], text: 'No remote IO either' }),
      code('SessionChanged'),
    )
  }

  assert.equal(calls, 1)
})

function document(did, handle = 'bob.test') {
  return {
    '@context': ['https://www.w3.org/ns/did/v1'],
    id: did,
    alsoKnownAs: ['at://' + handle],
    verificationMethod: [
      {
        id: did + '#atproto_kem',
        controller: did,
        type: 'Multikey',
        publicKeyMultibase: 'zTestKey',
      },
    ],
    service: [
      {
        id: did + '#atproto_pds',
        type: 'AtprotoPersonalDataServer',
        serviceEndpoint: 'https://bob-pds.test',
      },
    ],
  }
}

for (const did of ['did:web:bob.test', 'did:plc:abcdefghijklmnopqrstuvwx']) {
  test(
    'built-in handle and DID resolution for ' +
      did +
      ' never uses the session for remote reads',
    async () => {
      const authenticated = []
      const publicUrls = []
      const session = {
        did: alice,
        async fetchHandler(path) {
          assert.equal(this, session)
          authenticated.push(path)
          assert.equal(
            path,
            '/xrpc/com.atproto.identity.resolveHandle?handle=bob.test',
          )

          return json({ did })
        },
      }
      const client = new sdk.AtmailClient({ session, ...config })
      getClientAdapter(client).network.options.fetch = async (url, init) => {
        assert.equal(new Headers(init.headers).get('authorization'), null)
        publicUrls.push(String(url))

        if (url.hostname === 'bob-pds.test') {
          return json({ error: 'RecordNotFound' }, 400)
        }

        assert.equal(
          String(url),
          did.startsWith('did:web:')
            ? 'https://bob.test/.well-known/did.json'
            : 'https://plc.directory/' + encodeURIComponent(did),
        )

        return json(document(did))
      }

      await assert.rejects(
        client.send({ to: ['bob.test'], text: 'Lookup' }),
        code('AtmailUnavailable'),
      )
      assert.equal(authenticated.length, 1)
      assert(
        publicUrls.some((url) =>
          url.startsWith(
            'https://bob-pds.test/xrpc/com.atproto.repo.getRecord?',
          ),
        ),
      )
    },
  )
}

test('handle reverse binding and DID-document identity are checked before publication', async () => {
  const did = 'did:web:bob.test'

  for (const wrongDocument of [
    document(did, 'someone-else.test'),
    document('did:web:someone-else.test'),
  ]) {
    const session = {
      did: alice,
      async fetchHandler() {
        return json({ did })
      },
    }
    const client = new sdk.AtmailClient({ session, ...config })
    const urls = []
    getClientAdapter(client).network.options.fetch = async (url) => {
      urls.push(String(url))

      return json(wrongDocument)
    }

    await assert.rejects(
      client.send({ to: ['bob.test'], text: 'Reject mismatched identity' }),
    )
    assert(urls.every((url) => url === 'https://bob.test/.well-known/did.json'))
  }
})

test('adapter construction and injection are absent from package exports', async () => {
  assert.equal(sdk.SpacesAdapter, undefined)
  assert.equal(sdk.SpacesNetwork, undefined)
  assert.equal(sdk.AtmailClientCore, undefined)
  await assert.rejects(import('@atmail/sdk/dist/internal/client.js'), {
    code: 'ERR_PACKAGE_PATH_NOT_EXPORTED',
  })
})
