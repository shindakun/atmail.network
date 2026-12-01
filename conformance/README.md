# Atmail conformance fixtures

These fixtures implement the personal version 1 contracts in
[the specification](../specs/README.md). Run `npm ci`, `npm run check`, and
`npm test` from the project root with Node.js 22 or later.

`npm test` executes value, boundary, discovery, blob-integrity, and canonical
encoding checks. `npm run check` also validates schema references, fixture
manifests, and the record values in transaction scenarios. It does **not** execute
the provider/client transaction and lifecycle workflows.

## Files

| File or directory | Purpose |
| --- | --- |
| `fixtures/records/*.json` | Reusable valid record and object examples, encoded as AT Protocol Lex JSON. |
| `fixtures/contexts.json` | Record keys and trusted-context inputs for those examples. |
| `fixtures/cases/*.json` | Concrete input values, context, and separate Lexicon/Atmail outcomes. |
| `fixtures/boundaries.json` | Compact recipes for exact field and record size boundaries. |
| `fixtures/canonical.json` | Literal canonical CBOR hex, encoded lengths, CIDs, and derived mail keys. |
| `fixtures/blobs.json`, `fixtures/blobs/notes.txt` | Actual attachment bytes and expected size/CID checks. |
| `fixtures/discovery.json` | Version selection and effective advertised limits. |
| `fixtures/transactions.json` | Atomicity, conflict, replay, editing, and deletion vectors for a Spaces-backed harness. |
| `fixtures/lifecycles.json` | Client/provider workflows for retention, migration, duplicate suppression, and notification recovery. |
| `fixtures/spaces/*.json` | Spaces read-path vectors generated from `@atproto/space`: KEM, MACs, credential signatures, credentials, STAR archives, and LtHash ops. See [Spaces vectors](#spaces-vectors). |

Fixture DIDs are schematic `did:example` identities. They are not resolved over
the network. Record fixtures validate metadata; attachment-size boundary recipes
change declared sizes without allocating real 25 MiB files. Import conformance
must separately verify fetched bytes, as illustrated by the blob fixture.

## Record-case format

Each case is self-contained:

```json
{
  "id": "case-name",
  "value": { "$type": "network.atmail.label", "name": "Work" },
  "context": { "recordKey": "41b1dbb4-9d74-43ed-b0ae-9224b4503aaa" },
  "expect": { "lexicon": true, "atmail": true }
}
```

`expect.lexicon` includes the record's key schema and AT data-model validity.
`expect.atmail` adds version 1 semantic checks. A case may pass Lexicon validation
but fail Atmail validation: duplicate recipients, an incorrect envelope CID, or
an unsupported draft body are examples. For such cases, `expect.code` identifies
the specific violated rule. Codes are **fixture diagnostics**, not
proposed RPC error names.

`UnsupportedVersion`, `UnsupportedEnvelope`, and `UnsupportedDraftBody`
mean that this profile cannot process that value. They do not close the Lexicon
unions or authorize destroying unfamiliar data. In particular, an unfamiliar
body in a draft must be preserved and cannot be edited or sent by this runner's
Markdown-only composer. An unfamiliar body in a finalized envelope can pass
without Markdown's `text` field. The envelope and draft Lexicons reference fixed
`contents` schemas through direct references. Contents objects omit `$type`;
body union variants retain it. Malformed headers fail Lexicon validation even
with an unknown body type. Atmail separately checks identity, recipient uniqueness,
attachment coverage, and the other contextual rules. Validators preserve unknown
body fields and do not claim to validate or render an unfamiliar body profile.

State placement is `inbox` or `outbox`; Outbox requires `sentAt`. Labels contain
fixed names (`archive`, `trash`, `screen`) and custom UUIDs in one array. Atmail
checks label syntax and uniqueness, and restricts `screen` to Inbox. Fixed labels
need no records and count toward the same 100-entry limit. Lifecycle fixtures
cover default-view filtering, review, and deletion while `trash` remains present.
Records use record-CID CAS: no-op updates and changes that restore identical
contents preserve or restore the CID. Drafts always require their content fields;
they have no lifecycle state or marker form.

Context fields have these meanings:

| Field | Meaning |
| --- | --- |
| `recordKey` | Repository key, required for record validation. |
| `ownerDid` | Declaring account or store owner. |
| `authorDid` | Already-authenticated author of a delivery. |
| `space` | Authenticated destination mailbox space reference; its authority identifies the recipient. |
| `limits` | Receiver-advertised limits, after declaration validation. |
| `envelope` | Exact retained envelope used to check a state key. |

The helper compares trusted inputs; it does not authenticate a PDS, resolve a
DID, fetch blobs, or reconstruct repository provenance. Checks needing omitted
context are not performed. Provider conformance must supply that context from
verified sources.

## Boundary recipes

Each entry starts with `records/{record}.json` and its context. Operations are:

- `string`: set the array-of-keys `path` to `unit` repeated `count` times followed
  by `suffix`.
- `array`: set `path` to `count` items. `dids` uses `did:example:recipient{i}`;
  `uuids` uses `00000000-0000-4000-8000-` followed by the index in 12 lowercase
  hexadecimal digits. `mixedLabels` begins with the three fixed labels, then UUIDs.
  `sentRecipients` uses Bob with role `to` followed by
  distinct `did:example:recipient{i}` entries with role `bcc`. `ancestors` uses distinct message IDs with
  the manifest's `referenceItem`. Draft Bcc boundaries start with empty To and Cc lists.
- `attachments`: repeat the example blob metadata `count` times with the given
  declared `size`, and generate corresponding file descriptions with indices
  `0..count-1` and names `file-{i}`.
- `encoded-size`: add a top-level unknown string field `padding`, containing only
  ASCII `x`, until canonical DRISL-CBOR length is exactly `targetBytes`. Include
  map, key, and string-header overhead; do not measure JSON or just the string.

Expected outcomes are `valid`, `lexicon-invalid`, or `protocol-invalid`. The last
also has the expected diagnostic `code`. The tests include exact limits and the
next invalid value, multibyte UTF-8, grapheme clusters, repeated blob references,
and whole-record overhead. Unknown fields count toward encoded-size caps.

## Canonical vectors

Convert Lex JSON `$link` and `$bytes` representations to native links and bytes
before encoding. `encodedHex` is the expected canonical DRISL-CBOR byte sequence;
`cid` is CIDv1, codec `0x71`, SHA-256. Hash the entire envelope, including unknown
fields and ordered attachment positions. Map insertion order is irrelevant.

The runner checks the literal expected vectors with `@atproto/lex-cbor` and
independently with `@ipld/dag-cbor` plus Node's SHA-256 implementation. These
vectors use the common canonical subset of those codecs. Mail keys hash the
canonical two-string tuple `[senderDid, messageId]`, never JSON or the envelope CID.

## Provider and client scenarios

`transactions.json` supplies complete initial records, batches, and expected
outcomes. `collection`, `rkey`, `action`, `value`, and `expectedCid` are an abstract
fixture format. **`expectedCid` is not a proposed Spaces request field.** Map the
operations to the actual API once it exposes per-record CAS. All operations in a
scenario target its specified store space and writer repository. Conditions must
be checked inside the atomic transaction and again following internal retries.

For `parallel`, start the batches from the same initial snapshot; require the
specified success/conflict counts and one of `finalAlternatives`. For `steps`,
execute in order and check each outcome. `unchanged` requires every record and
committed operation to remain as before the failed batch. A conflict includes
an expected-CID mismatch, a missing update/delete target, or a create collision;
the wire error mapping remains a Spaces dependency.

Drafts are ordinary editable records. Draft send coordination, retry recovery,
and cleanup are client-managed. Transaction scenarios cover content conflicts
and conditional deletion without lifecycle markers or send claims.

Only after all intended publications are confirmed may the sender atomically
save a pair with private recipients, `placement: outbox`, and `sentAt`.
Transaction `preconditions` describe external facts the harness must establish;
store batches alone cannot verify publication ordering. Lifecycle scenarios
exercise that ordering, partial sends, copy-save failures, and recovery without
republication.

Client-managed work is not required to be portable. Losing it must not trigger
publication from a saved draft or an absent sent copy. An uncertain copy save
must not recreate a deleted pair based on absence alone. Example records are
setup templates; initialize linked records and trusted context as required.
These workflows need a real implementation and are not replaced with a toy
transaction model in `npm test`.

Lifecycle scenarios may use `initialClientState` to describe local operation
knowledge, separate from synchronized records. `preparedMailRecord` and
`preparedStateRecord` name the record templates that the client prepared for its
copy save; an unknown commit outcome means the client did not receive confirmation.
An optional `appliesWhen` selects a supported deployment configuration:
`foreground-only-receiver` or `multiple-importers`. These scenarios do not
require every implementation to provide either architecture or background import.
All implementations must preserve the same import and duplicate-suppression
invariants for their supported configurations. Recipient import rules may choose
initial read state and labels within Inbox; a later import must preserve the
winning initial state even when another importer's policy differs.

## Draft Spaces validator compatibility

The published `@atproto/lex-document` version does not yet recognize the draft
`space` definition or `space-ref` format, and its AT URI validator predates
Spaces record addressing. The committed schemas use the draft's real forms.
The local adapter:

1. Checks `space` keys, titles, and collection NSIDs, then uses an empty object
   only as a placeholder while building published runtime validators.
2. Substitutes URI validation for the draft address formats in the runtime copy,
   then checks space references and Spaces record URIs explicitly. Ordinary
   public AT URIs remain valid at the Lexicon layer; Atmail import provenance
   specifically requires a Spaces delivery URI.
3. Expands omitted main reference fragments to `#main` for the runtime builder.
   It does not alter `$type` values, emitted Lexicons, or input records.

The raw documents and all concrete Lexicon case outcomes were also checked
against the unmodified Spaces branch source at
[`355b73380411a24c751b9896ee9e17f5b593bca7`](https://github.com/bluesky-social/atproto/tree/355b73380411a24c751b9896ee9e17f5b593bca7).
Repeat that stronger check with a local checkout or extracted snapshot:

```sh
npm run check:spaces -- /path/to/atproto-permissioned-data
```

The command bundles the upstream validator sources into an ignored temporary
cache, reads the Atmail schemas and fixtures, and removes its generated bundle.
It changes neither source checkout. It validates draft schema compatibility;
it does not establish availability of the future Spaces CAS API.

## Spaces vectors

`fixtures/spaces/` holds vectors for an implementation of the Spaces read path.
`scripts/space-vectors.mjs` generates them from a checkout at the same pinned
revision, with `@atproto/space` built:

```sh
npm run vectors:spaces -- /path/to/atproto            # write the files
npm run vectors:spaces -- /path/to/atproto --check    # fail if they are stale
npm run vectors:spaces -- /path/to/atproto --verify values.json
```

Every `expect` is the result of the upstream code: `{ok: true, ...}` or
`{ok: false, error, message}`. Keys come from fixed labels, and P-256 signing is
deterministic, so the files are byte-stable. `--verify` checks values from
another implementation: credential signature headers, KEM shared secrets, and
MAC request headers.
