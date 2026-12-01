package validate_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/validate"
	"github.com/shindakun/atmail.network/internal/conformance"
)

func readJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := conformance.Read(name)
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

type boundary struct {
	ID          string `json:"id"`
	Record      string `json:"record"`
	Operation   string `json:"operation"`
	Path        []any  `json:"path"`
	Unit        string `json:"unit"`
	Count       int    `json:"count"`
	Suffix      string `json:"suffix"`
	ItemKind    string `json:"itemKind"`
	Size        int64  `json:"size"`
	TargetBytes int    `json:"targetBytes"`
	Expected    string `json:"expected"`
	Code        string `json:"code"`
}

// set assigns data at path, creating maps for missing keys.
func set(value map[string]any, path []any, data any) {
	var target any = value
	for i, key := range path {
		last := i == len(path)-1
		switch k := key.(type) {
		case string:
			m := target.(map[string]any)
			if last {
				m[k] = data
				return
			}
			if m[k] == nil {
				m[k] = map[string]any{}
			}
			target = m[k]
		case json.Number:
			n, _ := k.Int64()
			a := target.([]any)
			if last {
				a[n] = data
				return
			}
			target = a[n]
		}
	}
}

func syntheticUUID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012x", i) }

func encodedSize(t *testing.T, value map[string]any) int {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	v, err := encoding.FromLexJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	n, err := encoding.EncodedSize(v)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// padTo sets an unknown string field so the canonical encoding is exactly size bytes.
func padTo(t *testing.T, value map[string]any, size int) {
	t.Helper()
	value["padding"] = ""
	count := size - encodedSize(t, value)
	for range 10 {
		if count < 0 {
			t.Fatalf("cannot pad below %d bytes", size)
		}
		value["padding"] = strings.Repeat("x", count)
		delta := size - encodedSize(t, value)
		if delta == 0 {
			return
		}
		count += delta
	}
	t.Fatal("unable to construct exact encoded boundary")
}

func TestBoundaries(t *testing.T) {
	var fixture struct {
		Cases         []boundary     `json:"cases"`
		ReferenceItem map[string]any `json:"referenceItem"`
	}
	readJSON(t, "boundaries.json", &fixture)
	var contexts map[string]conformance.Context
	readJSON(t, "contexts.json", &contexts)
	if len(fixture.Cases) != 40 {
		t.Fatalf("found %d boundaries, want 40", len(fixture.Cases))
	}
	for _, b := range fixture.Cases {
		t.Run(b.ID, func(t *testing.T) {
			var value map[string]any
			readJSON(t, "records/"+b.Record+".json", &value)
			switch b.Operation {
			case "string":
				set(value, b.Path, strings.Repeat(b.Unit, b.Count)+b.Suffix)
			case "array":
				items := make([]any, b.Count)
				for i := range items {
					switch {
					case b.ItemKind == "sentRecipients" && i == 0:
						items[i] = map[string]any{"did": "did:example:bob", "role": "to"}
					case b.ItemKind == "sentRecipients":
						items[i] = map[string]any{"did": fmt.Sprintf("did:example:recipient%d", i), "role": "bcc"}
					case b.ItemKind == "dids":
						items[i] = fmt.Sprintf("did:example:recipient%d", i)
					case b.ItemKind == "mixedLabels" && i < 3:
						items[i] = []string{"archive", "trash", "screen"}[i]
					case b.ItemKind == "uuids" || b.ItemKind == "mixedLabels":
						items[i] = syntheticUUID(i)
					default:
						ref := map[string]any{}
						for k, v := range fixture.ReferenceItem {
							ref[k] = v
						}
						ref["messageId"] = syntheticUUID(i)
						items[i] = ref
					}
				}
				if b.Record == "draft" {
					contents := value["contents"].(map[string]any)
					contents["to"], contents["cc"] = []any{}, []any{}
				}
				set(value, b.Path, items)
			case "attachments":
				blob := value["attachments"].([]any)[0].(map[string]any)
				attachments := make([]any, b.Count)
				files := make([]any, b.Count)
				for i := range attachments {
					a := map[string]any{}
					for k, v := range blob {
						a[k] = v
					}
					a["size"] = b.Size
					attachments[i] = a
					files[i] = map[string]any{"attachment": i, "name": fmt.Sprintf("file-%d", i)}
				}
				value["attachments"] = attachments
				value["contents"].(map[string]any)["files"] = files
			case "encoded-size":
				padTo(t, value, b.TargetBytes)
			default:
				t.Fatalf("unknown operation %q", b.Operation)
			}
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			expect := conformance.Expect{
				Lexicon: b.Expected != "lexicon-invalid",
				Atmail:  b.Expected == "valid",
				Code:    b.Code,
			}
			check(t, raw, context(t, contexts[b.Record]), expect)
		})
	}
}

func TestBlob(t *testing.T) {
	var fixture struct {
		File string          `json:"file"`
		Blob json.RawMessage `json:"blob"`
	}
	readJSON(t, "blobs.json", &fixture)
	data, err := conformance.Read(fixture.File)
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := encoding.FromLexJSON([]byte(`{"blob":` + string(fixture.Blob) + `}`))
	if err != nil {
		t.Fatal(err)
	}
	ref := wrapped["blob"].(atdata.Blob)
	if err := validate.Blob(ref, data); err != nil {
		t.Errorf("valid bytes: %v", err)
	}
	if got := validate.CodeOf(validate.Blob(ref, append(append([]byte{}, data...), 'x'))); got != validate.BlobSizeMismatch {
		t.Errorf("appended byte: got %q", got)
	}
	corrupt := append([]byte{}, data...)
	corrupt[0] ^= 1
	if got := validate.CodeOf(validate.Blob(ref, corrupt)); got != validate.BlobCidMismatch {
		t.Errorf("flipped byte: got %q", got)
	}
}

func TestDiscovery(t *testing.T) {
	var fixture struct {
		Versions []struct {
			Advertised []int64 `json:"advertised"`
			Supported  []int64 `json:"supported"`
			Selected   *int64  `json:"selected"`
		} `json:"versions"`
		Limits []struct {
			Advertised json.RawMessage `json:"advertised"`
			Effective  validateLimits  `json:"effective"`
		} `json:"limits"`
	}
	readJSON(t, "discovery.json", &fixture)
	if len(fixture.Versions) != 4 || len(fixture.Limits) != 3 {
		t.Fatalf("found %d version and %d limit cases, want 4 and 3", len(fixture.Versions), len(fixture.Limits))
	}
	for i, f := range fixture.Versions {
		var want int64
		if f.Selected != nil {
			want = *f.Selected
		}
		if got := validate.SelectVersion(f.Advertised, f.Supported); got != want {
			t.Errorf("version case %d: got %d, want %d", i, got, want)
		}
	}
	for i, f := range fixture.Limits {
		advertised, err := encoding.FromLexJSON(f.Advertised)
		if err != nil {
			t.Fatal(err)
		}
		if got := validate.EffectiveLimits(advertised); got != validate.Limits(f.Effective) {
			t.Errorf("limits case %d: got %+v, want %+v", i, got, f.Effective)
		}
	}
}

type validateLimits struct {
	MaxDeliveryBytes        int64 `json:"maxDeliveryBytes"`
	MaxAttachments          int64 `json:"maxAttachments"`
	MaxAttachmentBytes      int64 `json:"maxAttachmentBytes"`
	MaxTotalAttachmentBytes int64 `json:"maxTotalAttachmentBytes"`
}
