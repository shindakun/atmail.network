# Atmail webapp example

A small three-account mail app backed by the real TypeScript SDK and the integration suite’s disposable Spaces network. Alice, Bob, and Carol each have a temporary `did:web` account on a separate PDS.

From the repository root, with Docker running and Node 22.13 or later:

```sh
npm run demo
```

Open **<http://127.0.0.1:4173>**. Startup builds the pinned Spaces PDS and SDK, creates the accounts and spaces, and sends a few welcome messages. The containers stay running after the command returns.

Switch accounts, compose a message to one or both peers, reply, and browse Inbox or Outbox. The app syncs every two seconds while visible. Search filters the messages loaded in the current folder; use **Load more** to fetch older mail. Markdown bodies display as plain text. Replies show “Earlier in this conversation” by resolving ancestor references against the selected account’s retained Inbox and Outbox, even when the delivery omits context. Originals must match the exact envelope CID. Forwarded context fills remaining gaps and keeps its attribution; unavailable ancestors are shown as missing. A retained parent can also supply older context. Lookups never use another account’s private store.

```sh
npm run demo:stop
```

This stops only the saved demo project and deletes its PDS volumes, accounts, temporary CA, and keys. Starting again creates a fresh workspace. The test CA lasts two days; restart the demo to renew it.

For a subsequent run with unchanged source and existing images:

```sh
npm run demo -- --no-build
# Or choose a different localhost port:
npm run demo -- --no-build --port=4175
```

Run `demo:stop` before starting another demo. Omit `--no-build` after changing source. Run metadata is under `e2e/artifacts/`; `e2e/.cache/demo.json` identifies the active Compose project. The existing network and benchmark commands use separate projects and do not stop the demo.

## How it works

```text
Browser → demo Node server → AtmailClient → private HTTPS gateway → three PDSes
```

- `client.ts` is the browser UI. It uses the example’s same-origin JSON API.
- `backend.ts` constructs the public `AtmailClient` with an authenticated AT Protocol session and mailbox/store addresses. It calls `send`, `reply`, `resumeSend`, `syncMailbox`, `listMail`, and `getMail`; it does not use the SDK’s internal adapter or fault hooks.
- `server.ts` serves the UI and API. Account credentials stay here. The integration harness provisions the temporary identities, spaces, DNS, and certificates.
- `build.mjs` transpiles the browser TypeScript using the SDK’s existing TypeScript dependency. No extra package installation or browser framework is needed.

The SDK currently runs in Node, so the example deliberately uses a server between the browser and PDSes. The Docker network retains the integration suite’s private DNS and HTTPS trust configuration. For the interactive demo, the Node server also joins a separate bridge so Docker can forward its web port. The PDSes and gateway remain on the private network. Only the web app’s port is published, bound to `127.0.0.1`; no hosts-file edits or system CA installation are needed.

## Scope

This is a local shared demo, with an account picker instead of user authentication. Anyone using its localhost interface can operate all three accounts. It is not a deployable multi-user mail service.

The UI covers sending, receiving, replies, and listing. It omits attachments, drafts, labels, and rich Markdown rendering. Read-state edits, archive, deletion, and self-addressed mail are also omitted because the pinned Spaces revision does not yet expose the CAS operations those SDK flows require.

Each send has a browser-generated request ID. Repeated HTTP requests reuse the server’s existing send job, and interrupted SDK sends retain their checkpoint for explicit retry. A pending request is saved in the tab’s session storage so reloading can reconnect to that job. Server jobs and credentials are in memory: this is browser-reload recovery, not durable recovery across server restarts. Restart the whole demo to reset it; do not use real mail or credentials here.

## Checks

```sh
npm run demo:check
# Use existing images only when source is unchanged:
npm run demo:check -- --no-build
```

This starts a separate disposable network, runs the HTTP integration tests, and removes its containers, volumes, and secrets even on failure. Tests exercise three-PDS delivery and replies, history resolution across Inbox and Outbox, context fallback and attribution, CID mismatches and missing ancestors, duplicate request handling, checkpoint recovery after a lost publication response, and the localhost/origin boundary.

The Docker build also runs ESLint, Prettier, and TypeScript checks for the example, SDK, and network harness. The webapp shares the repository’s existing tooling and pinned SDK dependencies.

The SDK includes available context by default. The demo opts to omit an ancestor
for its author or visible To/Cc recipients and include it for new recipients.
This is a client heuristic: addressing a message does not prove receipt. Context
selection is fixed in the send checkpoint, so retries cannot change history or
message identity. No private Bcc list is shared.
