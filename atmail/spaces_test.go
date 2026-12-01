package atmail

import (
	"context"
	"testing"
)

func TestMailFromRows(t *testing.T) {
	mail := Snapshot{RecordKey: "k", Value: map[string]any{"$type": collMail}}
	state := Snapshot{RecordKey: "k", Value: map[string]any{"$type": collState}}
	marker := func(status string, version int64) Snapshot {
		return Snapshot{RecordKey: "k", Value: map[string]any{"version": version, "status": status}}
	}
	tests := map[string]struct {
		rows map[string]Snapshot
		kind MailKind
		code Code
	}{
		"empty":           {map[string]Snapshot{}, MailAbsent, ""},
		"pair":            {map[string]Snapshot{collMail: mail, collState: state}, MailPresent, ""},
		"pair and marker": {map[string]Snapshot{collMail: mail, collState: state, collRetention: marker("retained", 1)}, MailPresent, ""},
		"deleted":         {map[string]Snapshot{collRetention: marker("deleted", 1)}, MailDeleted, ""},
		"marker only":     {map[string]Snapshot{collRetention: marker("retained", 1)}, 0, CodeInconsistentStore},
		"mail only":       {map[string]Snapshot{collMail: mail}, 0, CodeInconsistentStore},
		"bad status":      {map[string]Snapshot{collRetention: marker("gone", 1)}, 0, CodeInvalidRetentionMarker},
		"bad version":     {map[string]Snapshot{collRetention: marker("retained", 2)}, 0, CodeInvalidRetentionMarker},
	}
	for name, tt := range tests {
		got, err := mailFromRows(tt.rows)
		if tt.code != "" {
			if CodeOf(err) != tt.code {
				t.Errorf("%s: got %v, want %s", name, err, tt.code)
			}
			continue
		}
		if err != nil || got.Kind != tt.kind {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
}

func TestBookkeepingKey(t *testing.T) {
	a, err := bookkeepingKey("at:space/did:example:bob/network.atmail.mailbox/x/did:example:alice/network.atmail.delivery/1")
	b, _ := bookkeepingKey("at:space/did:example:bob/network.atmail.mailbox/x/did:example:alice/network.atmail.delivery/2")
	if err != nil || a == b || len(a) < 50 {
		t.Fatalf("%s %s %v", a, b, err)
	}
}

// Plans that need CAS are refused before any request: the fake session
// fails every call, so reaching the network would return another error.
func TestCommitGatesCAS(t *testing.T) {
	ad := &spacesAdapter{session: fakeSession{alice}, did: alice, store: aliceSt}
	store := Store{OwnerDID: alice, Space: aliceSt}
	for name, plan := range map[string]*storePlan{
		"conditional check": {store: store, checks: []recordCheck{{collection: collMail, recordKey: "k", expected: "bafy"}}},
		"update":            {store: store, checks: []recordCheck{{collection: collMail, recordKey: "k"}}, writes: []write{{action: "update", recordKey: "k", value: map[string]any{"$type": collMail}}}},
		"unwritten check":   {store: store, checks: []recordCheck{{collection: collMail, recordKey: "k"}}},
	} {
		if err := ad.commit(context.Background(), plan, nil); CodeOf(err) != CodeSpacesCasUnavailable {
			t.Errorf("%s: got %v", name, err)
		}
	}
	other := &storePlan{store: Store{OwnerDID: bob, Space: bobSt}}
	if err := ad.commit(context.Background(), other, nil); CodeOf(err) != CodeInvalidStore {
		t.Errorf("other store: %v", err)
	}
	unguarded := &storePlan{store: store, writes: []write{{action: "create", recordKey: "k", value: map[string]any{"$type": collMail}}}}
	if err := ad.commit(context.Background(), unguarded, nil); CodeOf(err) != CodeInvalidStorePlan {
		t.Errorf("unguarded write: %v", err)
	}
}
