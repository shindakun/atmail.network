package spaces

import (
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
)

const cidA = "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"
const cidB = "bafyreidpw4cbv6gr4ukh33z23pvvrpr3wi4gnpmi4doamlsl3sa4rgri2a"

func TestParseWriter(t *testing.T) {
	good := map[string]any{"$type": "com.atproto.space.defs#repoWrite", "repo": "did:web:a.test", "repoRev": "3mbcq3p7ad42b", "data": atdata.Bytes{1}, "spaceRev": "3mbcq3p7ad42c"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for key, val := range good {
			m[key] = val
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	if _, err := parseWriter(good); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{
		"not object":  "x",
		"bad repo":    with("repo", "alice"),
		"bad rev":     with("spaceRev", "x"),
		"bad repoRev": with("repoRev", "x"),
		"no data":     with("data", nil),
		"other type":  with("$type", "com.atproto.space.defs#other"),
	} {
		if _, err := parseWriter(v); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseCommit(t *testing.T) {
	good := map[string]any{"ver": int64(1), "repo": "did:web:a.test", "space": "at:space/did:web:b.test/network.atmail.mailbox/x", "rev": "3mbcq3p7ad42b", "data": atdata.Bytes{1}}
	if _, err := parseCommit(good); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ver", "repo", "space", "rev", "data"} {
		m := map[string]any{}
		for key, val := range good {
			m[key] = val
		}
		m[k] = "bad"
		if _, err := parseCommit(m); err == nil {
			t.Errorf("bad %s: accepted", k)
		}
	}
	if _, err := parseCommit("x"); err == nil {
		t.Error("not an object: accepted")
	}
}

func TestParseOp(t *testing.T) {
	ok := []map[string]any{
		{"collection": "a.b.c", "rkey": "k", "cid": cidA, "prev": nil},
		{"collection": "a.b.c", "rkey": "k", "cid": nil, "prev": cidA},
		{"collection": "a.b.c", "rkey": "k", "cid": cidA, "prev": cidB},
	}
	for _, m := range ok {
		if _, err := parseOp(m); err != nil {
			t.Errorf("%v: %v", m, err)
		}
	}
	bad := []any{
		"x",
		map[string]any{"collection": "nsid", "rkey": "k", "cid": cidA},
		map[string]any{"collection": "a.b.c", "rkey": "..", "cid": cidA},
		map[string]any{"collection": "a.b.c", "rkey": "k", "cid": nil, "prev": nil},
		map[string]any{"collection": "a.b.c", "rkey": "k", "cid": 1},
		map[string]any{"collection": "a.b.c", "rkey": "k", "cid": "bafkreifq3zlstga44k3fzyxv547qwtmcfxlccs3c5a7vv4pxa5chsbnyqm"},
		map[string]any{"collection": "a.b.c", "rkey": "k", "prev": "nope"},
	}
	for _, v := range bad {
		if _, err := parseOp(v); err == nil {
			t.Errorf("%v: accepted", v)
		}
	}
}

func TestApply(t *testing.T) {
	r := func(k, cid string) repo.Record {
		return repo.Record{Collection: "a.b.c", RKey: syntax.RecordKey(k), CID: syntax.CID(cid)}
	}
	c := func(k, cid string) Change {
		return Change{Collection: "a.b.c", RKey: syntax.RecordKey(k), CID: syntax.CID(cid)}
	}
	got := apply([]repo.Record{r("1", cidA), r("2", cidA)}, []Change{
		c("1", ""),   // delete
		c("2", cidB), // update
		c("3", cidA), // create
		c("3", ""),   // delete what was created
		c("1", cidB), // re-create
	})
	want := []repo.Record{r("1", cidB), r("2", cidB)}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v", got)
	}
}

func TestRPCErrorMessage(t *testing.T) {
	e := &RPCError{Status: 400, Code: "RecordNotFound", Message: "gone"}
	if s := e.Error(); !strings.Contains(s, "400") || !strings.Contains(s, "RecordNotFound") {
		t.Fatal(s)
	}
}
