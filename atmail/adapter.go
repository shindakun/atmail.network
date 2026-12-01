package atmail

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/spaces"
)

// adapter is the IO boundary of the client, as the SDK's AtmailAdapter is:
// identity, publication, delivery and blob reads, and the own store. The
// Spaces adapter implements it; tests use a memory adapter.
type adapter interface {
	// resolveHandle resolves a handle and checks the DID document names it.
	resolveHandle(ctx context.Context, handle string) (syntax.DID, error)
	// discover returns a recipient's declared mailbox, version, and limits.
	discover(ctx context.Context, did syntax.DID) (Recipient, error)
	// publishDelivery publishes one delivery, reconciling any earlier
	// attempt first. It never publishes the same delivery twice.
	publishDelivery(ctx context.Context, d PreparedDelivery, blobs []AttachmentData) (Publication, error)
	// getDelivery reads and verifies a delivery.
	getDelivery(ctx context.Context, uri string) (*AuthenticatedDelivery, error)
	// readBlob reads one blob of at most maxBytes from a writer in a space.
	readBlob(ctx context.Context, blob atdata.Blob, space syntax.SpaceRef, writer syntax.DID, maxBytes int64) ([]byte, error)
	// getMail reads the pair and retention marker under a mail key.
	getMail(ctx context.Context, store Store, recordKey string) (MailSnapshot, error)
	// storePairs reads every complete, undeleted pair in the store.
	storePairs(ctx context.Context, store Store) ([]PairSnapshot, error)
	// listWriters returns one page of the mailbox writer set.
	listWriters(ctx context.Context, mailbox syntax.SpaceRef, cursor string) (*spaces.WritersPage, error)
	// repoSnapshot reads and verifies a writer's whole repo. It returns
	// errRepoNotFound for an absent repo.
	repoSnapshot(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID) (*spaces.Snapshot, error)
	// repoDelta reads and verifies a writer's ops since base.
	repoDelta(ctx context.Context, mailbox syntax.SpaceRef, writer syntax.DID, base spaces.Baseline) (*spaces.Delta, error)
	// commit uploads blobs, then applies the plan atomically. It returns
	// CodeWriteConflict only when the batch did not commit.
	commit(ctx context.Context, plan *storePlan, blobs []AttachmentData) error
}
