// Package conformance loads the fixtures in conformance/fixtures for Go tests.
package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
)

// Context is the trusted context of a record case. See conformance/README.md.
type Context struct {
	RecordKey string          `json:"recordKey,omitempty"`
	OwnerDID  string          `json:"ownerDid,omitempty"`
	AuthorDID string          `json:"authorDid,omitempty"`
	Space     string          `json:"space,omitempty"`
	Limits    json.RawMessage `json:"limits,omitempty"`
	Envelope  json.RawMessage `json:"envelope,omitempty"`
}

// Expect is the outcome a case requires.
type Expect struct {
	Lexicon bool   `json:"lexicon"`
	Atmail  bool   `json:"atmail"`
	Code    string `json:"code,omitempty"`
}

// Case is one file in conformance/fixtures/cases.
type Case struct {
	ID      string          `json:"id"`
	Value   json.RawMessage `json:"value"`
	Context Context         `json:"context"`
	Expect  Expect          `json:"expect"`
}

// Dir returns the absolute path of conformance/fixtures.
func Dir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "conformance", "fixtures")
}

// Read returns the bytes of a fixture file, relative to conformance/fixtures.
func Read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(Dir(), filepath.FromSlash(name)))
}

// Cases returns every record case, sorted by file name.
func Cases() ([]Case, error) {
	paths, err := filepath.Glob(filepath.Join(Dir(), "cases", "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	cases := make([]Case, 0, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var c Case
		if err := json.Unmarshal(b, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		cases = append(cases, c)
	}
	return cases, nil
}
