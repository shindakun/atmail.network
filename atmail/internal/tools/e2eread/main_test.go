package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The e2e suite runs the read itself; these cover input handling.
func TestRunRejectsBadInput(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, []byte("no certificates"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := map[string]any{
		"space": "at:space/did:web:bob.test/network.atmail.mailbox/incoming", "writer": "did:web:alice.test",
		"collection": "network.atmail.delivery", "rkey": "3mbcq3p7ad401", "credential": "x.y.z",
		"credentialKey": strings.Repeat("11", 32),
	}
	with := func(k string, v any) string {
		m := map[string]any{}
		for key, val := range good {
			m[key] = val
		}
		m[k] = v
		b, _ := json.Marshal(m)
		return string(b)
	}
	for name, in := range map[string]string{
		"not json":       "{",
		"bad space":      with("space", "nope"),
		"bad writer":     with("writer", "nope"),
		"bad collection": with("collection", "nope"),
		"bad rkey":       with("rkey", ".."),
		"bad key hex":    with("credentialKey", "zz"),
		"bad key":        with("credentialKey", "00"),
		"missing ca":     with("caFile", filepath.Join(t.TempDir(), "absent.pem")),
		"empty ca":       with("caFile", empty),
	} {
		if _, err := run(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
