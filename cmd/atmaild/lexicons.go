package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/internal/pwsession"
	"github.com/shindakun/atmail.network/internal/safehttp"
	"github.com/shindakun/atmail.network/lexicons"
)

// The NSID authority of every Atmail Lexicon. A PDS resolves the Lexicons
// through a TXT record at _lexicon.<authority> (docs/0008-m4-plan.md §3).
const lexiconAuthority = "atmail.network"

const lexiconUsage = `Usage:
  atmaild lexicons publish -pds URL -identifier HANDLE_OR_DID
      Write every Atmail Lexicon as a com.atproto.lexicon.schema record in the
      account, then print the DNS record to add. The password comes from the
      ATMAIL_PASSWORD environment variable.
  atmaild lexicons check
      Resolve _lexicon.atmail.network and compare each published record with
      the Lexicons in this build.
`

func lexiconsCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, lexiconUsage)
		return errors.New("lexicons needs publish or check")
	}
	switch args[0] {
	case "publish":
		return publishLexicons(ctx, args[1:])
	case "check":
		return checkLexicons(ctx, args[1:])
	}
	fmt.Fprint(os.Stderr, lexiconUsage)
	return fmt.Errorf("unknown lexicons command %q", args[0])
}

// localLexicons returns the embedded Lexicon documents by NSID.
func localLexicons() (map[string]map[string]any, error) {
	docs := map[string]map[string]any{}
	err := fs.WalkDir(lexicons.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		raw, err := lexicons.FS.ReadFile(path)
		if err != nil {
			return err
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		id, _ := doc["id"].(string)
		if !strings.HasPrefix(id, "network.atmail.") {
			return fmt.Errorf("%s: id %q is not a network.atmail NSID", path, id)
		}
		docs[id] = doc
		return nil
	})
	return docs, err
}

func sortedIDs(docs map[string]map[string]any) []string {
	ids := make([]string, 0, len(docs))
	for id := range docs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func publishLexicons(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("lexicons publish", flag.ContinueOnError)
	pds := fs.String("pds", "", "PDS URL of the account that holds the Lexicons")
	identifier := fs.String("identifier", "", "handle or DID of that account")
	caFile := fs.String("ca-file", "", "PEM file of root CAs that replace the system roots")
	allowPrivate := fs.Bool("allow-private", false, "allow private network addresses (test networks only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	password := os.Getenv("ATMAIL_PASSWORD")
	if *pds == "" || *identifier == "" || password == "" {
		fmt.Fprint(os.Stderr, lexiconUsage)
		return errors.New("publish needs -pds, -identifier, and ATMAIL_PASSWORD")
	}
	docs, err := localLexicons()
	if err != nil {
		return err
	}
	net, err := networkConfig(*caFile, *allowPrivate)
	if err != nil {
		return err
	}
	client := safehttp.NewClient(safehttp.Config{AllowPrivate: net.AllowPrivate, RootCAs: net.RootCAs})
	session, err := pwsession.Login(ctx, client, *pds, *identifier, password)
	if err != nil {
		return err
	}
	for _, id := range sortedIDs(docs) {
		record := map[string]any{"$type": "com.atproto.lexicon.schema"}
		for k, v := range docs[id] {
			record[k] = v
		}
		body, _ := json.Marshal(map[string]any{
			"repo": session.DID().String(), "collection": "com.atproto.lexicon.schema",
			"rkey": id, "record": record, "validate": false,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://pds.invalid/xrpc/com.atproto.repo.putRecord", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := session.Do(req)
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: HTTP %d: %s", id, resp.StatusCode, data)
		}
		fmt.Println("published", id)
	}
	fmt.Printf("\nAdd this DNS record, then run: atmaild lexicons check\n\n  _lexicon.%s.  TXT  \"did=%s\"\n", lexiconAuthority, session.DID())
	return nil
}

func checkLexicons(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("lexicons check", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	txt, err := net.DefaultResolver.LookupTXT(ctx, "_lexicon."+lexiconAuthority)
	if err != nil {
		return fmt.Errorf("_lexicon.%s: %w", lexiconAuthority, err)
	}
	var did syntax.DID
	for _, t := range txt {
		if v, ok := strings.CutPrefix(t, "did="); ok {
			if did, err = syntax.ParseDID(v); err != nil {
				return fmt.Errorf("_lexicon.%s: %w", lexiconAuthority, err)
			}
		}
	}
	if did == "" {
		return fmt.Errorf("_lexicon.%s has no did= TXT record", lexiconAuthority)
	}
	client := safehttp.NewClient(safehttp.Config{})
	dir := &identity.BaseDirectory{HTTPClient: *client, PLCURL: identity.DefaultPLCURL, SkipHandleVerification: true}
	ident, err := dir.LookupDID(ctx, did)
	if err != nil {
		return err
	}
	pds := ident.PDSEndpoint()
	if pds == "" {
		return fmt.Errorf("%s has no PDS", did)
	}
	docs, err := localLexicons()
	if err != nil {
		return err
	}
	bad := 0
	for _, id := range sortedIDs(docs) {
		u := pds + "/xrpc/com.atproto.repo.getRecord?" + url.Values{
			"repo": {did.String()}, "collection": {"com.atproto.lexicon.schema"}, "rkey": {id},
		}.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		var got struct {
			Value map[string]any `json:"value"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&got)
		_ = resp.Body.Close()
		delete(got.Value, "$type")
		switch {
		case resp.StatusCode != http.StatusOK || err != nil:
			fmt.Printf("missing  %s (HTTP %d)\n", id, resp.StatusCode)
			bad++
		case !reflect.DeepEqual(got.Value, docs[id]):
			fmt.Printf("differs  %s\n", id)
			bad++
		default:
			fmt.Printf("ok       %s\n", id)
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d Lexicons are missing or differ in %s", bad, len(docs), did)
	}
	fmt.Printf("all %d Lexicons match in %s\n", len(docs), did)
	return nil
}
