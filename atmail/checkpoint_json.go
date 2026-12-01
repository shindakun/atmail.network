package atmail

import (
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// The JSON form of a checkpoint. Data-model values are atproto JSON, so the
// CIDs they hash to survive the round trip.

type checkpointJSON struct {
	Version           int               `json:"version"`
	Store             syntax.SpaceRef   `json:"store"`
	Prepared          preparedJSON      `json:"prepared"`
	Blobs             []attachmentJSON  `json:"blobs"`
	Publications      []publicationJSON `json:"publications"`
	Copy              *pairJSON         `json:"copy,omitempty"`
	CopySaveAttempted bool              `json:"copySaveAttempted"`
	Result            *resultJSON       `json:"result,omitempty"`
}

type preparedJSON struct {
	Envelope    json.RawMessage `json:"envelope"`
	EnvelopeCID syntax.CID      `json:"envelopeCid"`
	RecordKey   string          `json:"recordKey"`
	Recipients  []recipientRole `json:"recipients"`
	Deliveries  []deliveryJSON  `json:"deliveries"`
}

type recipientRole struct {
	DID  syntax.DID `json:"did"`
	Role Role       `json:"role"`
}

type deliveryJSON struct {
	DID       syntax.DID      `json:"did"`
	Mailbox   syntax.SpaceRef `json:"mailbox"`
	Version   int64           `json:"version"`
	Limits    json.RawMessage `json:"limits,omitempty"`
	RecordKey string          `json:"recordKey"`
	URI       string          `json:"uri"`
	CID       syntax.CID      `json:"cid"`
	Value     json.RawMessage `json:"value"`
}

type attachmentJSON struct {
	Blob  json.RawMessage `json:"blob"`
	Bytes []byte          `json:"bytes"`
}

type publicationJSON struct {
	URI         string     `json:"uri"`
	CID         syntax.CID `json:"cid"`
	ConfirmedAt string     `json:"confirmedAt"`
}

type pairJSON struct {
	RecordKey string          `json:"recordKey"`
	Mail      json.RawMessage `json:"mail"`
	State     json.RawMessage `json:"state"`
}

type resultJSON struct {
	RecordKey   string     `json:"recordKey"`
	EnvelopeCID syntax.CID `json:"envelopeCid"`
	Suppressed  bool       `json:"suppressed"`
}

// MarshalJSON writes the checkpoint for storage.
func (cp *SendCheckpoint) MarshalJSON() ([]byte, error) {
	out := checkpointJSON{Version: cp.Version, Store: cp.Store, CopySaveAttempted: cp.CopySaveAttempted}
	var err error
	p := &cp.Prepared
	if out.Prepared.Envelope, err = json.Marshal(p.Envelope); err != nil {
		return nil, err
	}
	out.Prepared.EnvelopeCID, out.Prepared.RecordKey = p.EnvelopeCID, p.RecordKey
	for _, r := range p.Recipients {
		out.Prepared.Recipients = append(out.Prepared.Recipients, recipientRole(r))
	}
	for _, d := range p.Deliveries {
		dj := deliveryJSON{DID: d.Recipient.DID, Mailbox: d.Recipient.Mailbox, Version: d.Recipient.Version, RecordKey: d.RecordKey, URI: d.URI, CID: d.CID}
		if d.Recipient.Limits != nil {
			if dj.Limits, err = json.Marshal(d.Recipient.Limits); err != nil {
				return nil, err
			}
		}
		if dj.Value, err = json.Marshal(d.Value); err != nil {
			return nil, err
		}
		out.Prepared.Deliveries = append(out.Prepared.Deliveries, dj)
	}
	for _, b := range cp.Blobs {
		raw, err := json.Marshal(b.Blob)
		if err != nil {
			return nil, err
		}
		out.Blobs = append(out.Blobs, attachmentJSON{Blob: raw, Bytes: b.Bytes})
	}
	for _, pub := range cp.Publications {
		out.Publications = append(out.Publications, publicationJSON(pub))
	}
	if cp.Copy != nil {
		pj := &pairJSON{RecordKey: cp.Copy.RecordKey}
		if pj.Mail, err = json.Marshal(cp.Copy.Mail); err != nil {
			return nil, err
		}
		if pj.State, err = json.Marshal(cp.Copy.State); err != nil {
			return nil, err
		}
		out.Copy = pj
	}
	if cp.Result != nil {
		out.Result = &resultJSON{RecordKey: cp.Result.RecordKey, EnvelopeCID: cp.Result.EnvelopeCID, Suppressed: cp.Result.Suppressed}
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads a stored checkpoint. ResumeSend validates it before any
// network action.
func (cp *SendCheckpoint) UnmarshalJSON(b []byte) error {
	var in checkpointJSON
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	out := SendCheckpoint{Version: in.Version, Store: in.Store, CopySaveAttempted: in.CopySaveAttempted}
	var err error
	if out.Prepared.Envelope, err = fromJSON(in.Prepared.Envelope); err != nil {
		return fmt.Errorf("checkpoint envelope: %w", err)
	}
	out.Prepared.EnvelopeCID, out.Prepared.RecordKey = in.Prepared.EnvelopeCID, in.Prepared.RecordKey
	for _, r := range in.Prepared.Recipients {
		out.Prepared.Recipients = append(out.Prepared.Recipients, SentRecipient(r))
	}
	for _, d := range in.Prepared.Deliveries {
		pd := PreparedDelivery{Recipient: Recipient{DID: d.DID, Mailbox: d.Mailbox, Version: d.Version}, RecordKey: d.RecordKey, URI: d.URI, CID: d.CID}
		if len(d.Limits) > 0 {
			if pd.Recipient.Limits, err = fromJSON(d.Limits); err != nil {
				return fmt.Errorf("checkpoint limits: %w", err)
			}
		}
		if pd.Value, err = fromJSON(d.Value); err != nil {
			return fmt.Errorf("checkpoint delivery: %w", err)
		}
		out.Prepared.Deliveries = append(out.Prepared.Deliveries, pd)
	}
	for _, a := range in.Blobs {
		wrapped, err := fromJSON([]byte(`{"b":` + string(a.Blob) + `}`))
		if err != nil {
			return fmt.Errorf("checkpoint blob: %w", err)
		}
		blob, ok := wrapped["b"].(atdata.Blob)
		if !ok {
			return fmt.Errorf("checkpoint blob is not a blob")
		}
		out.Blobs = append(out.Blobs, AttachmentData{Blob: blob, Bytes: a.Bytes})
	}
	for _, p := range in.Publications {
		out.Publications = append(out.Publications, Publication(p))
	}
	if in.Copy != nil {
		pair := &MailPair{RecordKey: in.Copy.RecordKey}
		if pair.Mail, err = fromJSON(in.Copy.Mail); err != nil {
			return fmt.Errorf("checkpoint copy: %w", err)
		}
		if pair.State, err = fromJSON(in.Copy.State); err != nil {
			return fmt.Errorf("checkpoint copy: %w", err)
		}
		out.Copy = pair
	}
	if in.Result != nil {
		out.Result = &SentMessage{RecordKey: in.Result.RecordKey, EnvelopeCID: in.Result.EnvelopeCID, Suppressed: in.Result.Suppressed}
	}
	*cp = out
	return nil
}
