package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every Lexicon file in the repo is embedded and published, under its own ID.
func TestLocalLexiconsMatchFiles(t *testing.T) {
	docs, err := localLexicons()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("../../lexicons/network/atmail/*.json")
	adapter, _ := filepath.Glob("../../lexicons/network/atmail/adapter/*.json")
	files = append(files, adapter...)
	if len(files) == 0 || len(docs) != len(files) {
		t.Fatalf("%d embedded, %d files", len(docs), len(files))
	}
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		found := false
		for id := range docs {
			found = found || strings.Contains(string(raw), `"id": "`+id+`"`)
		}
		if !found {
			t.Errorf("%s is not embedded", f)
		}
	}
	for _, space := range []string{"network.atmail.mailbox", "network.atmail.store"} {
		main, _ := docs[space]["defs"].(map[string]any)["main"].(map[string]any)
		if main["type"] != "space" {
			t.Errorf("%s main type %v, want space", space, main["type"])
		}
	}
}
