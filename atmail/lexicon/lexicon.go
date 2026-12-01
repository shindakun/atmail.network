// Package lexicon validates Atmail values against the network.atmail Lexicons.
//
// It applies Lexicon-layer rules only: schema shape, string formats, and the
// record key. Atmail rules from the spec live in package validate.
package lexicon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"

	indigo "github.com/bluesky-social/indigo/atproto/lexicon"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/lexicons"
)

// objectWrapper is a synthetic record type. indigo exposes validation for
// records only, so embedded objects (envelope, markdown) are validated as the
// single member of a closed union inside this record.
const objectWrapper = "network.atmail.internal.objectWrapper"

// ErrUnknownSchema reports a $type with no Atmail definition.
var ErrUnknownSchema = errors.New("UnknownSchema")

// Catalog holds the parsed Lexicons.
type Catalog struct {
	indigo *indigo.BaseCatalog
	// raw holds the unmodified documents by NSID, for format checks indigo
	// cannot perform.
	raw map[string]map[string]any
}

// Load returns the catalog of embedded Lexicons. It parses them once.
var Load = sync.OnceValues(func() (*Catalog, error) { return load(lexicons.FS) })

func load(fsys fs.FS) (*Catalog, error) {
	c := &Catalog{indigo: indigo.NewBaseCatalog(), raw: map[string]map[string]any{}}
	var objects []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		id, _ := doc["id"].(string)
		if want := strings.ReplaceAll(strings.TrimSuffix(p, ".json"), "/", "."); id != want {
			return fmt.Errorf("%s: id %q does not match path", p, id)
		}
		c.raw[id] = doc
		defs, _ := doc["defs"].(map[string]any)
		for name, def := range defs {
			if m, _ := def.(map[string]any); m["type"] == "object" {
				objects = append(objects, ref(id, name))
			}
		}
		patched := cloneJSON(doc)
		stripATURIFormat(patched)
		return c.add(patched)
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(objects)
	wrapper := map[string]any{
		"lexicon": 1,
		"id":      objectWrapper,
		"defs": map[string]any{"main": map[string]any{
			"type": "record",
			"key":  "any",
			"record": map[string]any{
				"type":     "object",
				"required": []any{"value"},
				"properties": map[string]any{
					"value": map[string]any{"type": "union", "refs": objects, "closed": true},
				},
			},
		}},
	}
	if err := c.add(wrapper); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Catalog) add(doc map[string]any) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	var sf indigo.SchemaFile
	if err := json.Unmarshal(b, &sf); err != nil {
		return fmt.Errorf("%v: %w", doc["id"], err)
	}
	return c.indigo.AddSchemaFile(sf)
}

// IDs returns the NSIDs of the loaded Atmail Lexicons, sorted.
func (c *Catalog) IDs() []string {
	ids := make([]string, 0, len(c.raw))
	for id := range c.raw {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Validate checks a data-model value against the definition its $type names.
// rkey is required for records and ignored for objects.
func (c *Catalog) Validate(value map[string]any, rkey string) error {
	t, _ := value["$type"].(string)
	id, name, _ := strings.Cut(t, "#")
	if name == "" {
		name = "main"
	}
	def := c.def(id, name)
	if def == nil || def["type"] == "space" {
		return fmt.Errorf("%w: %q", ErrUnknownSchema, t)
	}
	if def["type"] == "record" {
		if err := indigo.ValidateRecord(c.indigo, value, t, 0); err != nil {
			return err
		}
		if err := checkKey(def["key"], rkey); err != nil {
			return err
		}
	} else {
		wrapped := map[string]any{"$type": objectWrapper, "value": value}
		if err := indigo.ValidateRecord(c.indigo, wrapped, objectWrapper, 0); err != nil {
			return err
		}
	}
	return c.checkATURIs(def, value, id)
}

func (c *Catalog) def(id, name string) map[string]any {
	defs, _ := c.raw[id]["defs"].(map[string]any)
	d, _ := defs[name].(map[string]any)
	return d
}

func checkKey(key any, rkey string) error {
	if rkey == "" {
		return errors.New("MissingRecordKey")
	}
	k, _ := key.(string)
	switch {
	case strings.HasPrefix(k, "literal:"):
		if rkey != strings.TrimPrefix(k, "literal:") {
			return fmt.Errorf("record key %q must be %q", rkey, k)
		}
		return nil
	case k == "tid":
		_, err := syntax.ParseTID(rkey)
		return err
	case k == "nsid":
		_, err := syntax.ParseNSID(rkey)
		return err
	default:
		_, err := syntax.ParseRecordKey(rkey)
		return err
	}
}

// checkATURIs applies the at-uri format that stripATURIFormat removed. A value
// passes as a Spaces record URI or as an ordinary AT URI.
func (c *Catalog) checkATURIs(def map[string]any, value any, id string) error {
	if value == nil || def == nil {
		return nil
	}
	switch def["type"] {
	case "record":
		rec, _ := def["record"].(map[string]any)
		return c.checkATURIs(rec, value, id)
	case "ref":
		r, _ := def["ref"].(string)
		rid, name := splitRef(r, id)
		return c.checkATURIs(c.def(rid, name), value, rid)
	case "union":
		obj, _ := value.(map[string]any)
		t, _ := obj["$type"].(string)
		refs, _ := def["refs"].([]any)
		for _, r := range refs {
			if s, _ := r.(string); s == t {
				rid, name := splitRef(t, id)
				return c.checkATURIs(c.def(rid, name), value, rid)
			}
		}
	case "array":
		items, _ := def["items"].(map[string]any)
		arr, _ := value.([]any)
		for _, v := range arr {
			if err := c.checkATURIs(items, v, id); err != nil {
				return err
			}
		}
	case "object":
		obj, _ := value.(map[string]any)
		props, _ := def["properties"].(map[string]any)
		for k, p := range props {
			pd, _ := p.(map[string]any)
			if err := c.checkATURIs(pd, obj[k], id); err != nil {
				return err
			}
		}
	case "string":
		s, ok := value.(string)
		if ok && def["format"] == "at-uri" {
			if IsSpaceRecordURI(s) {
				return nil
			}
			if _, err := syntax.ParseATURI(s); err != nil {
				return fmt.Errorf("invalid at-uri %q", s)
			}
		}
	}
	return nil
}

// IsSpaceRecordURI reports whether s is a full Spaces record URI:
// at:space/{authority}/{spaceType}/{spaceKey}/{writer}/{collection}/{rkey}.
// indigo's ParseSpaceURI also accepts a URI that names only the space.
func IsSpaceRecordURI(s string) bool {
	u, err := syntax.ParseSpaceURI(s)
	return err == nil && strings.Count(s, "/") == 6 &&
		u.Repo() != "" && u.Collection() != "" && u.RecordKey() != ""
}

func splitRef(r, base string) (string, string) {
	id, name, ok := strings.Cut(r, "#")
	if id == "" {
		id = base
	}
	if !ok || name == "" {
		name = "main"
	}
	return id, name
}

func ref(id, name string) string {
	if name == "main" {
		return id
	}
	return id + "#" + name
}

// stripATURIFormat removes format "at-uri" from string definitions. indigo's
// at-uri check rejects Spaces record URIs (at:space/...); checkATURIs applies
// the format instead.
func stripATURIFormat(v any) {
	switch t := v.(type) {
	case map[string]any:
		if t["type"] == "string" && t["format"] == "at-uri" {
			delete(t, "format")
		}
		for _, child := range t {
			stripATURIFormat(child)
		}
	case []any:
		for _, child := range t {
			stripATURIFormat(child)
		}
	}
}

func cloneJSON(doc map[string]any) map[string]any {
	b, _ := json.Marshal(doc)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}
