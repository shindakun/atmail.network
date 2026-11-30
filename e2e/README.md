# Atmail network integration tests

TypeScript SDK and transport tests run against three real PDS containers built from the unmodified
Spaces revision pinned in [upstream.json](upstream.json). Accounts use temporary,
root-hostname `did:web` identities. No PLC server or public accounts are involved.

The latest correctness results are recorded in [VERIFICATION.md](VERIFICATION.md).
For delivery timing, use the separate [latency benchmark](benchmarks/README.md):
`npm run bench:latency` runs warm/cold clients across four topologies and three
network-delay levels, reporting publication, discovery, and retention p50/p95.
The [latest measured results](LATENCY.md) include the full matrix and raw artifacts.

## Run

Install Docker Desktop (or another Docker engine with Compose), Node.js 24+, and
OpenSSL. From the repository root:

```sh
npm run test:e2e

# Reuse already-built images after a run with the same code.
npm run test:e2e -- --no-build

# Select a scenario while debugging.
ATMAIL_TEST_PATTERN='lost write response' npm run test:e2e -- --no-build

# Require conditional-write coverage; currently fails for missing upstream CAS.
ATMAIL_STRICT_CAPABILITIES=1 npm run test:e2e -- --no-build

# Run SDK flows through the network adapter.
ATMAIL_TEST_PATTERN='SDK:' npm run test:e2e -- --no-build

# Credential expiry uses the real ten-minute PDS lifetime.
ATMAIL_TEST_EXPIRY=1 ATMAIL_TEST_PATTERN='natural.*expiry' npm run test:e2e -- --no-build

# Include that slow case in a complete run.
ATMAIL_TEST_EXPIRY=1 npm run test:e2e

# Fast tests of fault matching; no Docker required.
npm run test:e2e:unit
```

The first run downloads a digest-checked source archive and builds the upstream
`pds-build` target, then builds the SDK and type-checks this suite inside the image. The SDK links its experimental
Spaces peer dependencies from that same pinned workspace.
Subsequent builds use Docker's cache. Dependencies and images need internet access
during setup; the test network itself is internal and publishes no host ports.

Each run gets its own Compose project, PDS volumes, CA, secrets, and artifact folder.
The runner removes its containers, network, volumes, and generated secrets afterward,
including on test failure. It retains images and the downloaded source cache.

## Layout

```mermaid
flowchart LR
  C["TypeScript clients: separate sessions and credential keys"] --> G["HTTPS fault proxy + private did:web documents"]
  G --> A["PDS A"]
  G --> B["PDS B"]
  G --> D["PDS C"]
  A --> G
  B --> G
  D --> G
  G --> N["Client notification receivers"]
```

The PDSes have separate databases and blob stores. Their advertised HTTPS endpoints
resolve to the gateway through Docker DNS. An ephemeral CA signs a certificate
covering those endpoints and the private identity hostnames. TLS verification stays
enabled. The PDS's explicit development/SSRF configuration permits this private
network; these settings are confined to the test containers.

Multiple-device cases use independent TypeScript clients with separate account
sessions and P-256 credential keys. Hard-crash cases also fork a real client process
and recover its persisted pending-send checkpoint. Client requests carry a test routing
label, removed before forwarding. PDS-to-PDS traffic is identified by its Docker
source address. This allows per-client and per-host faults without a Docker socket
inside any container.

Account bootstrap uses signed `createAccount`, publishes the PDS-recommended
signing and KEM keys in its DID document, then activates the account. The harness
does not bypass authentication or seed PDS databases.

## Coverage

| Area                      | Scenarios and assertions                                                                                                                                                                                                         |
| ------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Publication and discovery | Colocated/split/three-host fan-in and fan-out; partial sends; missing versus unavailable declarations; mailbox replacement; unsupported versions and tightened limits; exact identity/version preserved after uncertain commits. |
| Synchronization           | Writers and records change between pages; source cleanup; interrupted reads; history clearing; digest verification and full recovery; failed reads leave the baseline unchanged.                                                 |
| First retention           | Competing create-only batches; rollback on a second-operation collision; lost commit responses; corrupt attachments and failed uploads; cleanup before record/blob fetch never creates a partial pair.                           |
| Hard crashes              | Deterministic gates before forwarding and after the PDS response; SIGKILL of a recipient PDS or a separate sending-client process on either side of commit; checkpoint/read reconciliation without duplicate publication.        |
| Credentials and lifecycle | Actual credential expiry during pagination and renewal; membership removal denies renewal; explicit signed revocation stops an existing credential; mailbox deletion and sender deactivation preserve retained records/blobs.    |
| Notifications             | Lost, delayed and duplicate notices; persisted retry after restart; wrong writer/audience rejected; unknown callback tokens rejected; claimed revisions never replace verified progress.                                         |
| Privacy and content       | Independent device keys, unauthorized reads, public endpoint isolation, space-scoped blobs, Bcc, forged envelope sender, unfamiliar bodies and extension fields.                                                                 |
| Transfer bounds           | Truncated/stalled responses; oversized bodies with/without Content-Length; 429 Retry-After and bounded 503 attempts; serial attachment fetches; no partial import.                                                               |

The default run omits the two natural credential-expiry tests (transport and SDK
renewal), each of which takes about ten minutes.
Enable it with `ATMAIL_TEST_EXPIRY=1`; no server clocks or JWT signatures are altered.

Fault rules match destination, XRPC path, and optional source. Gates expose only
request-phase metadata and can be released or dropped through the control API.
Timeouts bound both gates and client reads. The fixture client caps accumulated JSON
at 8 MiB, STAR snapshots at 32 MiB, and each blob at its declared size. Retry budgets
and serial attachment fetching are test-client policies, not protocol requirements.

The pinned Spaces revision does not automatically revoke existing credentials when
a member is removed. Tests verify renewal refusal separately from the authority's
signed `notifyCredentialsRevoked` request. An already issued credential otherwise
remains usable until expiry.

## Scope and capability gate

The suite runs the built-in Spaces connection through
`new AtmailClient({ session, mailbox, store })` from `@atmail/sdk`: send/resume, receive, sync/watch, mail
listing, and draft/label creation and listing. Existing import fault cases also
use SDK receive. Direct transport tests remain for protocol details, deliberately
malformed records, and atomic batch behavior that the SDK prevents callers from
constructing.

The adapter uses real authenticated requests, MAC/digest verification, independent
blob retention, and durable private bookkeeping. Updates, deletes, and self-mail
merges throw `SpacesCasUnavailableError` before uploads or writes. The suite checks
that rejection and unchanged stored state; it does not emulate CAS.

`capabilities.json` separates three categories:

- **Upstream:** atomic create batches work; record-CID conditions are missing.
- **Adapter:** implemented methods, explicitly gated operations, and remaining
  implementation work for the future CAS wire contract and deletion transitions.
- **Coverage:** SDK flows exercised by the suite, tests waiting for upstream CAS,
  and integrations not exercised here (production OAuth, public identity providers,
  notification callbacks). JUnit records which scenarios actually ran.

Strict capability mode fails until conditional writes and deletion/replay races
can be implemented and tested. The connection is built into the SDK; it is not listed as an upstream blocker.
The adapter interface and fault-routing hooks are internal to the test fixture.

## Failures and artifacts

Look in `e2e/artifacts/<run>/`:

- `tests.log` and `junit.xml`: test results and assertions.
- `services.log`: PDS and gateway logs.
- `network.jsonl`: route, fault, forwarding, and response-status metadata.
- `run.json`: source revision, image digest, Compose project, and run configuration.
- `capabilities.json`: evaluated coverage and missing Atmail capabilities.

The gateway trace excludes tokens, passwords, and message bodies. Accounts and
credentials are generated solely for this disposable network. Restart requests use
a file rendezvous: the host runner accepts only the three service names in its own
Compose project, and only graceful restart or SIGKILL followed by start.

The single [network.test.ts](tests/network.test.ts) entrypoint loads grouped cases
from `tests/cases/`. Keep that entrypoint so all cases share the temporary identity
allocator and run serially against one isolated network. Shared setup and assertions
live in [support.ts](tests/support.ts).

To add a case, use [client.ts](src/client.ts) for authenticated operations and
[faults.ts](src/faults.ts) for a targeted rule, then assert both resulting state and
the relevant trace. Avoid broad sleeps, in-process PDS mocks, or database mutation
to manufacture recovery behavior.
