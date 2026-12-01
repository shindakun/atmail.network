// Package atmail sends and imports Atmail mail over AT Protocol Spaces.
//
// It ports the TypeScript SDK in sdks/ts. Record values are data-model maps
// (map[string]any with indigo atdata types), as package validate checks them.
// See docs/0001-go-server-design.md and docs/0004-m2-plan.md.
package atmail

import (
	"errors"
	"fmt"

	"github.com/shindakun/atmail.network/atmail/validate"
)

// Code is a diagnostic code. Codes match the TypeScript SDK.
type Code string

// Workflow codes. Validation codes come from package validate.
const (
	CodeInvalidRecipientCount      Code = "InvalidRecipientCount"
	CodeTooManyAttachments         Code = "TooManyAttachments"
	CodeAttachmentTooLarge         Code = "AttachmentTooLarge"
	CodeAttachmentsTooLarge        Code = "AttachmentsTooLarge"
	CodeInvalidDid                 Code = "InvalidDid"
	CodeHandleMismatch             Code = "HandleMismatch"
	CodeAtmailUnavailable          Code = "AtmailUnavailable"
	CodeUnsupportedVersion         Code = "UnsupportedVersion"
	CodeEnvelopeCidMismatch        Code = "EnvelopeCidMismatch"
	CodeMailKeyMismatch            Code = "MailKeyMismatch"
	CodeRecipientSetMismatch       Code = "RecipientSetMismatch"
	CodeInvalidDeliveryURI         Code = "InvalidDeliveryUri"
	CodeDeliveryCidMismatch        Code = "DeliveryCidMismatch"
	CodeDeliveryURIMismatch        Code = "DeliveryUriMismatch"
	CodeDeliveryNotFound           Code = "DeliveryNotFound"
	CodeMailboxAuthorityMismatch   Code = "MailboxAuthorityMismatch"
	CodeInvalidMailboxType         Code = "InvalidMailboxType"
	CodeIncompletePublication      Code = "IncompletePublication"
	CodePublicationMismatch        Code = "PublicationMismatch"
	CodePublicationUncertain       Code = "PublicationUncertain"
	CodePublicationInProgress      Code = "PublicationInProgress"
	CodeUncertainCopySave          Code = "UncertainCopySave"
	CodeMissingRetentionProvenance Code = "MissingRetentionProvenance"
	CodeMissingSentAt              Code = "MissingSentAt"
	CodeInvalidImportState         Code = "InvalidImportState"
	CodeInvalidStore               Code = "InvalidStore"
	CodeInvalidStorePlan           Code = "InvalidStorePlan"
	CodeMissingBlob                Code = "MissingBlob"
	CodeBlobSizeMismatch           Code = "BlobSizeMismatch"
	CodeBlobCidMismatch            Code = "BlobCidMismatch"
	CodeInconsistentStore          Code = "InconsistentStore"
	CodeInvalidRetentionMarker     Code = "InvalidRetentionMarker"
	CodeRecordMismatch             Code = "RecordMismatch"
	CodeSenderMismatch             Code = "SenderMismatch"
	CodeUnsupportedCheckpoint      Code = "UnsupportedCheckpoint"
	CodeCheckpointStoreMismatch    Code = "CheckpointStoreMismatch"
	CodeInvalidCheckpoint          Code = "InvalidCheckpoint"
	CodeAttachmentCoverage         Code = "AttachmentCoverage"
	CodeBlobReferenceMismatch      Code = "BlobReferenceMismatch"
	CodeSpacesCasUnavailable       Code = "SpacesCasUnavailable"
	CodeWriteConflict              Code = "WriteConflict"
)

// Error is a failure with a diagnostic code.
type Error struct {
	Code    Code
	Message string
	Err     error
}

func (e *Error) Error() string {
	switch {
	case e.Message != "" && e.Err != nil:
		return fmt.Sprintf("atmail: %s: %s: %v", e.Code, e.Message, e.Err)
	case e.Message != "":
		return fmt.Sprintf("atmail: %s: %s", e.Code, e.Message)
	case e.Err != nil:
		return fmt.Sprintf("atmail: %s: %v", e.Code, e.Err)
	}
	return "atmail: " + string(e.Code)
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf returns the diagnostic code of err: an atmail code, a validation
// code, or "".
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if c := validate.CodeOf(err); c != "" {
		return Code(c)
	}
	return ""
}

// rule returns an Error with code when ok is false.
func rule(ok bool, code Code) error {
	if ok {
		return nil
	}
	return &Error{Code: code}
}

// ErrSpacesCasUnavailable gates actions that need record-CID CAS, which the
// pinned Spaces revision lacks (gap G1).
var ErrSpacesCasUnavailable = &Error{Code: CodeSpacesCasUnavailable, Message: "this action needs Spaces record-CID CAS, which the host does not support yet"}
