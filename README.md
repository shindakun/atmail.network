# Atmail proposal

Draft schemas and conformance fixtures for a mail on atproto spaces.
[specs/README.md](specs/README.md) is authoritative for protocol behavior.

- [Lexicon schemas](lexicons/network/atmail): 14 documents under `network.atmail`.
- [TypeScript SDK](sdks/ts/README.md): mail client, typed protocol tools, and adapter interfaces.
- [Conformance fixtures](conformance/README.md): record cases, size boundaries,
  canonical encodings, and provider/client scenarios.
- [Docker network tests](e2e/README.md): real Spaces PDSes, private did:web
  accounts, topology and fault scenarios, and explicit capability reporting.
- [Delivery latency benchmark](e2e/benchmarks/README.md): warm/cold SDK clients,
  topology and network-delay comparisons, with publication/discovery/retention timings.

```ts
import { AtmailClient } from '@atmail/sdk'

const client = new AtmailClient({
  session, // OAuthSession, or an authenticated agent.sessionManager.
  mailbox: 'at:space/did:example:alice/network.atmail.mailbox/self',
  store: 'at:space/did:example:alice/network.atmail.store/self',
})

const sent = await client.send({
  to: ['bob.example'], // Handles or DIDs; resolved and pinned before publishing.
  subject: 'Meeting notes',
  text: 'Here are the **notes** from today.',
  attachments: [
    {
      name: 'notes.txt',
      mimeType: 'text/plain',
      bytes: new TextEncoder().encode('Discuss the prototype.'),
    },
  ],
})

await client.reply(parent.recordKey, {
  to: ['bob.example'],
  cc: ['carol.example'],
  text: 'Adding Carol to the conversation.',
})

await client.syncMailbox()
const page = await client.listMail({ view: 'inbox', limit: 50 })

for (const mail of page.items) {
  console.log(mail.envelope, mail.state)

  await mail.markRead()
  await mail.archive()
  await mail.trash()
  await mail.restore() // Removes trash; other labels stay unchanged.
}
```

Use Node.js 22 or later:

```sh
npm ci
npm run check
npm test

# SDK dependencies and tests
npm --prefix sdks/ts ci
npm run test:sdk
```

The spec expects future record-CID CAS support inside Spaces `applyWrites`.
These files define no provisional CAS wire fields, delivery receipts, encrypted
mail profile, or offline-edit protocol. Transaction and lifecycle behavior must
be checked against an implementation when that dependency is available.

## Go

The Go library and the `atmaild` server are under construction. The design is
[docs/0001-go-server-design.md](docs/0001-go-server-design.md). Built so far:
M0 (validation, [docs/0002-m0-plan.md](docs/0002-m0-plan.md)), M1 (the Spaces
read path, [docs/0003-m1-plan.md](docs/0003-m1-plan.md)), and M2 (send and
import, [docs/0004-m2-plan.md](docs/0004-m2-plan.md)), and M3 (sync, listings,
and `atmaild` with the v0 API, [docs/0005-m3-plan.md](docs/0005-m3-plan.md)).
`npm run demo:check:atmaild` runs the demo tests against `atmaild`.

Use Go 1.27 or later, golangci-lint v2, and pre-commit:

```sh
make check   # gofmt, vet, golangci-lint, tests, markdownlint, go mod tidy check
make hooks   # install the pre-commit hooks
make help    # list every target
```

## Example webapp

Run `npm run demo` with Docker running, then open <http://127.0.0.1:4173>. The app uses three temporary accounts on the integration suite’s Spaces PDSes. Stop and erase the workspace with `npm run demo:stop`. See [the example README](examples/webapp/README.md) for architecture, limitations, and checks.
