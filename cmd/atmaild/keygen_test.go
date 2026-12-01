package main

import (
	"path/filepath"
	"testing"

	"github.com/shindakun/atmail.network/internal/auth"
)

func TestKeygenFilesLoad(t *testing.T) {
	dir := t.TempDir()
	key, client := filepath.Join(dir, "session.key"), filepath.Join(dir, "client.key")
	if err := keygen([]string{"-key-file", key, "-client-key", client}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.LoadKey(key); err != nil {
		t.Fatalf("session key: %v", err)
	}
	k, err := auth.LoadClientKey(client)
	if err != nil {
		t.Fatalf("client key: %v", err)
	}
	if len(auth.KeyID(k)) != 16 {
		t.Fatalf("key ID %q", auth.KeyID(k))
	}
	if err := keygen([]string{"-key-file", key}); err == nil {
		t.Fatal("keygen replaced a file")
	}
}
