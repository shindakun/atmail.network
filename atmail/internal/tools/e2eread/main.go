// Command e2eread reads one space record with the Go read client, for the
// e2e suite (docs/0003-m1-plan.md §6.4).
//
// The e2e PDSes issue credentials only to an authenticated session, which
// the Go library gains in M2. Until then the TypeScript harness obtains the
// credential and passes it here on stdin as JSON:
//
//	{"space": "at:space/...", "writer": "did:web:...", "collection": "...",
//	 "rkey": "...", "credential": "<jwt>", "credentialKey": "<hex P-256 key>",
//	 "caFile": "/pki/ca.pem", "allowPrivate": true}
//
// On success it prints {"uri", "cid", "value"} and exits 0. On failure it
// prints {"error": "..."} and exits 1.
package main

import (
	"context"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/identity"
	"github.com/shindakun/atmail.network/atmail/internal/safehttp"
	"github.com/shindakun/atmail.network/atmail/internal/spaces"
)

type input struct {
	Space         string `json:"space"`
	Writer        string `json:"writer"`
	Collection    string `json:"collection"`
	RKey          string `json:"rkey"`
	Credential    string `json:"credential"`
	CredentialKey string `json:"credentialKey"`
	CAFile        string `json:"caFile"`
	AllowPrivate  bool   `json:"allowPrivate"`
}

// staticGranter hands out the one credential it was given.
type staticGranter struct{ grant spaces.Grant }

func (g staticGranter) Grant(context.Context, syntax.SpaceRef) (spaces.Grant, error) {
	return g.grant, nil
}

func main() {
	out := json.NewEncoder(os.Stdout)
	rec, err := run(os.Stdin)
	if err != nil {
		_ = out.Encode(map[string]string{"error": err.Error()})
		os.Exit(1)
	}
	_ = out.Encode(rec)
}

func run(in io.Reader) (map[string]any, error) {
	var req input
	if err := json.NewDecoder(in).Decode(&req); err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	space, err := syntax.ParseSpaceRef(req.Space)
	if err != nil {
		return nil, err
	}
	writer, err := syntax.ParseDID(req.Writer)
	if err != nil {
		return nil, err
	}
	collection, err := syntax.ParseNSID(req.Collection)
	if err != nil {
		return nil, err
	}
	rkey, err := syntax.ParseRecordKey(req.RKey)
	if err != nil {
		return nil, err
	}
	keyBytes, err := hex.DecodeString(req.CredentialKey)
	if err != nil {
		return nil, fmt.Errorf("credentialKey: %w", err)
	}
	key, err := atcrypto.ParsePrivateBytesP256(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("credentialKey: %w", err)
	}

	cfg := safehttp.Config{AllowPrivate: req.AllowPrivate}
	if req.CAFile != "" {
		pem, err := os.ReadFile(req.CAFile)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("caFile holds no certificates")
		}
	}
	httpClient := safehttp.NewClient(cfg)
	ids, err := identity.New(identity.Config{HTTP: httpClient})
	if err != nil {
		return nil, err
	}
	client, err := spaces.New(spaces.Config{
		HTTP:     httpClient,
		Identity: ids,
		Granter:  staticGranter{spaces.Grant{Credential: req.Credential, Key: key}},
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	rec, err := client.GetRecord(ctx, space, writer, collection, rkey)
	if err != nil {
		return nil, err
	}
	return map[string]any{"uri": rec.URI, "cid": rec.CID, "value": rec.JSON}, nil
}
