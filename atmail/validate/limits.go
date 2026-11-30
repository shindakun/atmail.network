package validate

import (
	"bytes"

	"github.com/bluesky-social/indigo/atproto/atdata"

	"github.com/shindakun/atmail.network/atmail/encoding"
)

// Limits are the delivery limits of spec §3.4.
type Limits struct {
	MaxDeliveryBytes        int64
	MaxAttachments          int64
	MaxAttachmentBytes      int64
	MaxTotalAttachmentBytes int64
}

// Ceilings are the version 1 protocol ceilings (spec §5.5).
var Ceilings = Limits{
	MaxDeliveryBytes:        524288,
	MaxAttachments:          10,
	MaxAttachmentBytes:      26214400,
	MaxTotalAttachmentBytes: 26214400,
}

// EffectiveLimits returns the smaller of each advertised value and its
// ceiling. An omitted field uses the ceiling.
func EffectiveLimits(advertised map[string]any) Limits {
	pick := func(key string, ceiling int64) int64 {
		v, ok := advertised[key]
		if !ok {
			return ceiling
		}
		return min(num(v), ceiling)
	}
	return Limits{
		MaxDeliveryBytes:        pick("maxDeliveryBytes", Ceilings.MaxDeliveryBytes),
		MaxAttachments:          pick("maxAttachments", Ceilings.MaxAttachments),
		MaxAttachmentBytes:      pick("maxAttachmentBytes", Ceilings.MaxAttachmentBytes),
		MaxTotalAttachmentBytes: pick("maxTotalAttachmentBytes", Ceilings.MaxTotalAttachmentBytes),
	}
}

// SelectVersion returns the highest version both sides support, or 0 when
// there is no overlap (spec §3.3).
func SelectVersion(advertised, supported []int64) int64 {
	var best int64
	for _, a := range advertised {
		for _, s := range supported {
			if a == s && a > best {
				best = a
			}
		}
	}
	return best
}

// Blob checks attachment bytes against their blob reference.
func Blob(ref *atdata.Blob, data []byte) error {
	if int64(len(data)) != ref.Size {
		return &Error{Code: BlobSizeMismatch}
	}
	c, err := encoding.BlobCID(data)
	if err != nil || !bytes.Equal([]byte(c), []byte(ref.Ref.String())) {
		return &Error{Code: BlobCidMismatch}
	}
	return nil
}
