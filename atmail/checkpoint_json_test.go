package atmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestCheckpointJSON(t *testing.T) {
	w := newWorld(t)
	// Stop after the first publication, so the checkpoint holds one.
	w.aliceAd.fail["publish-lost-response"] = true
	_, err := w.alice.Send(context.Background(), message, SendOptions{})
	var se *SendError
	if !errors.As(err, &se) {
		t.Fatal(err)
	}
	// Add a publication by resuming once with the copy save failing.
	w.aliceAd.fail["commit-lost-response"] = true
	_, err = w.alice.ResumeSend(context.Background(), se.Checkpoint, SendOptions{})
	if !errors.As(err, &se) || se.Checkpoint.Copy == nil || len(se.Checkpoint.Publications) != 2 {
		t.Fatalf("got %v", err)
	}

	b, err := json.Marshal(se.Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	var back SendCheckpoint
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(&back)
	if err != nil || !bytes.Equal(b, again) {
		t.Fatalf("round trip differs: %v", err)
	}
	if err := validateCheckpoint(w.alice.store, &back); err != nil {
		t.Fatalf("stored checkpoint does not validate: %v", err)
	}
	// The restored checkpoint finishes the send without another publication.
	sent, err := w.alice.ResumeSend(context.Background(), &back, SendOptions{})
	if err != nil || sent.RecordKey != back.Prepared.RecordKey || w.n.creates != 2 {
		t.Fatalf("resume: %+v, %v, %d publications", sent, err, w.n.creates)
	}

	var bad SendCheckpoint
	for _, in := range []string{`{`, `{"prepared":{"envelope":1}}`, `{"blobs":[{"blob":{"x":1}}]}`} {
		if err := json.Unmarshal([]byte(in), &bad); err == nil {
			t.Errorf("%s: accepted", in)
		}
	}
}
