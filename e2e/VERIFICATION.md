# Verification: 2026-11-29

The default SDK/transport matrix passed **65 tests**, with two real-time expiry
tests skipped. It finished in 207.0 seconds against three real PDSes built from
the pinned, unmodified Spaces source on Docker Desktop 29.2.1 (Linux ARM64).
The SDK credential-renewal test also passed separately after actual expiry.
Together these runs passed 66 distinct integration tests.

| Check                          | Result                                                                       |
| ------------------------------ | ---------------------------------------------------------------------------- |
| Default integration matrix     | 65 passed, 2 intentionally skipped expiry tests.                             |
| SDK natural credential renewal | 1 passed separately in 612.5 seconds, using the real ten-minute lifetime.    |
| SDK regression tests           | 268 passed, including conformance fixtures and new session tests.            |
| Fault-control unit tests       | 2 passed.                                                                    |
| SDK and E2E static checks      | Lint, formatting, generated-file checks, examples and TypeScript passed.     |
| Strict capability mode         | Failed as expected for upstream CAS; recognized the built-in SDK connection. |

## Public client coverage

All SDK scenarios now construct `AtmailClient({ session, mailbox, store })` from
`@atmail/sdk`. The separate `@atmail/spaces` package and public adapter injection
have been removed. The integration fixture supplies real PDS-issued authenticated
sessions; it accesses internal hooks only for fault routing, pagination stress, and
credential assertions. DID resolution runs through the built-in resolver against
the private network's temporary `did:web` documents.

Coverage includes:

- Send, sync, list, attachment retention, and independent-device receive across
  colocated and split PDSes.
- Bcc fan-out, interrupted publication, saved checkpoint recovery, and a real
  sender-process SIGKILL after a delivery commits.
- Lost sent-copy responses reconciled through `resumeSend()` without more writes.
- Incremental sync, history clearing, fresh-client full recovery, keyset pagination,
  corrupted snapshots, cancellation, and polling watch.
- Draft/label creation, reads and listings; conditional actions rejected without writes.
- Competing imports, portable retention/deletion markers, source cleanup, and gated
  self-mail merges.
- Account changes and logout stopping requests from an already constructed client.
- Spaces credentials renewed after actual expiry through the session-backed connection.

Additional unit tests cover session validation and method binding, relative
session-authenticated paths, separation of public reads from session credentials,
`did:web` and `did:plc` resolution, reverse handle binding, and private package exports.

Import fault cases call `AtmailClient.receive()`, including cleanup,
corrupt/truncated/stalled/oversized attachments, failed uploads, retention crashes,
forged senders, extension preservation, and independent retention. Direct Spaces
tests cover transport mechanics, malformed inputs, and atomic batches below the SDK.

## Capabilities and limits

The [capability report](artifacts/2026-11-29T21-28-32.804Z-f7152550/capabilities.json)
separates missing upstream CAS, implemented/gated connection operations, unfinished
wire mapping and deletion transitions, and coverage not exercised here.
`SpacesCasUnavailableError` gates state/draft/label changes, permanent deletion,
and self-mail merges. Conditional writes are not emulated.

Internal retention and publication records preserve recovery knowledge. A preseeded
deleted marker proves recognition and portability; it does not prove an atomic
deletion transaction. That transaction still needs upstream CAS and its connection
implementation.

Listings currently read verified full snapshots and sort/filter locally, with a
32 MiB default snapshot limit. Watch uses polling. The session contract matches
`OAuthSession` and `agent.sessionManager`; a real OAuth authorization/refresh flow,
public identity-provider networking, and notification callback integration were not
exercised. See the [connection guide](../sdks/ts/docs/connection.md) for configuration
and recovery behavior, including conservative `PublicationUncertain` handling.

## Artifacts

Source revision: `355b73380411a24c751b9896ee9e17f5b593bca7`.
PDS image: `sha256:3291e5779c3c6f01d5c4507026f607fb8bebded04dd864559b99f748d4faf19c`.

Local artifacts are ignored by Git:

- Default matrix: [output](artifacts/2026-11-29T21-28-32.804Z-f7152550/tests.log),
  [JUnit](artifacts/2026-11-29T21-28-32.804Z-f7152550/junit.xml),
  [network trace](artifacts/2026-11-29T21-28-32.804Z-f7152550/network.jsonl),
  [build checks](artifacts/2026-11-29T21-28-32.804Z-f7152550/suite-build.log).
- SDK regression and fault controls:
  [268 SDK tests](artifacts/2026-11-29T21-28-32.804Z-f7152550/sdk-tests.log),
  [2 fault tests](artifacts/2026-11-29T21-28-32.804Z-f7152550/fault-unit-tests.log).
- Strict mode: [expected CAS failure](artifacts/2026-11-29T21-30-40.864Z-e57489ee/tests.log).
- SDK credential renewal: [output](artifacts/2026-11-29T21-24-12.708Z-9045cd4b/tests.log),
  [JUnit](artifacts/2026-11-29T21-24-12.708Z-9045cd4b/junit.xml).

The older transport-only natural-expiry test was unchanged and was not rerun for
this change. Its [previous passing result](artifacts/2026-11-29T20-38-17.621Z-0201aa7c/tests.log)
remains available. No clocks or signed token contents were modified.
