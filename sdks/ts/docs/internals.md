# Client internals

The public `AtmailClient` validates the session and space ownership, then constructs
the internal Spaces connection. `AtmailClientCore` handles protocol orchestration.
Its `AtmailAdapter` boundary exists for memory-backed unit tests; it is not a
package export or a supported extension point.

Tests import internal files by repository-relative paths. The integration fixture
uses the public session constructor and accesses the internal connection only for
fault routing, pagination stress, and credential assertions. Application code needs
neither these hooks nor custom DID/handle resolvers.

## Storage and transactions

The core passes authenticated snapshots and conditional store plans across the
internal boundary. Reads return a coherent mail/state pair, absence, or deletion
knowledge. Listings exclude deleted entries and use query-bound keyset cursors.

The connection validates an entire write plan before uploading blobs or writing.
It supports atomic create-only batches. Plans with CID conditions, updates,
deletes, or condition-only checks fail with `SpacesCasUnavailableError`.
Future CAS support must check every condition and apply all writes/bookkeeping in
one transaction, rejecting a stale batch without rebasing it.

First retention creates mail, state, and a private retention marker in one batch.
A complete preexisting pair can be read without a marker. A retained marker with
missing content is an inconsistency, not permission to recreate mail.

The connection writes three bookkeeping collections. Spec §5.11 defines them, and
their Lexicons are in `lexicons/network/atmail/adapter/`:

- `network.atmail.adapter.retention`: keyed by the mail key; contains sender,
  message ID, recipient and retained/deleted status. Deleted markers are recognized;
  the conditional transition to deleted remains gated.
- `network.atmail.adapter.publicationAttempt` and
  `network.atmail.adapter.publication`: immutable attempt and confirmation
  records keyed by the CID of `{ uri: deliveryUri }`. They preserve exact identity
  and confirmation time across restarts.

These records must remain portable with the private store. They do not schedule
sends. Application checkpoints hold pending work and attachment bytes.

## Verification and progress

Records are exposed only after MAC verification. Full snapshots verify their
complete digest; incremental reads verify every commit and the final digest before
exposing operations. Other collections and deletions participate in verification.
The in-memory verification mirror is separate from retained mail.

The core advances persisted sync progress only after imports commit. Missing
verification state causes a full scan. Notification hints cannot replace verified
progress; the current connection uses polling.

The memory adapter models orchestration and CAS for unit tests. It is not evidence
that the pinned Spaces server implements those conditional transactions.
