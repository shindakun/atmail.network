// Command e2email sends and receives Atmail with the Go library, for the e2e
// suite (docs/0004-m2-plan.md §6). It logs in with a password and reads one
// JSON request on stdin:
//
//	{"action": "send" | "receive", "pds": "https://pds-a.test",
//	 "identifier": "<did>", "password": "...", "mailbox": "...", "store": "...",
//	 "caFile": "/pki/ca.pem", "allowPrivate": true,
//	 "message": {"to": [...], "cc": [...], "bcc": [...], "subject": "...",
//	   "text": "...", "attachments": [{"name", "mimeType", "base64"}]},
//	 "uri": "<delivery URI to receive>"}
//
// It prints a JSON result and exits 0, or {"error", "code"} and exits 1.
package main

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/atmail/internal/pwsession"
	"github.com/shindakun/atmail.network/atmail/internal/safehttp"
)

type request struct {
	Action       string `json:"action"`
	PDS          string `json:"pds"`
	Identifier   string `json:"identifier"`
	Password     string `json:"password"`
	Mailbox      string `json:"mailbox"`
	Store        string `json:"store"`
	CAFile       string `json:"caFile"`
	AllowPrivate bool   `json:"allowPrivate"`
	Message      struct {
		To, Cc, Bcc []string
		Subject     string
		Text        string
		Attachments []struct {
			Name     string `json:"name"`
			MimeType string `json:"mimeType"`
			Base64   string `json:"base64"`
		}
	} `json:"message"`
	URI string `json:"uri"`
}

// lastCheckpoint keeps the most recent checkpoint, for delivery URIs.
type lastCheckpoint struct{ cp *atmail.SendCheckpoint }

func (l *lastCheckpoint) SaveCheckpoint(_ context.Context, cp *atmail.SendCheckpoint) error {
	l.cp = cp
	return nil
}

func main() {
	out := json.NewEncoder(os.Stdout)
	res, err := run(os.Stdin)
	if err != nil {
		_ = out.Encode(map[string]string{"error": err.Error(), "code": string(atmail.CodeOf(err))})
		os.Exit(1)
	}
	_ = out.Encode(res)
}

func run(in io.Reader) (map[string]any, error) {
	var req request
	if err := json.NewDecoder(in).Decode(&req); err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	net := atmail.NetworkConfig{AllowPrivate: req.AllowPrivate}
	if req.CAFile != "" {
		pem, err := os.ReadFile(req.CAFile)
		if err != nil {
			return nil, err
		}
		net.RootCAs = x509.NewCertPool()
		if !net.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("caFile holds no certificates")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	httpClient := safehttp.NewClient(safehttp.Config{AllowPrivate: net.AllowPrivate, RootCAs: net.RootCAs})
	session, err := pwsession.Login(ctx, httpClient, req.PDS, req.Identifier, req.Password)
	if err != nil {
		return nil, err
	}
	checkpoints := &lastCheckpoint{}
	client, err := atmail.New(atmail.Config{
		Session: session, Mailbox: syntax.SpaceRef(req.Mailbox), Store: syntax.SpaceRef(req.Store),
		Network: net, Checkpoints: checkpoints,
	})
	if err != nil {
		return nil, err
	}

	switch req.Action {
	case "send":
		m := req.Message
		input := atmail.ComposeInput{To: m.To, Cc: m.Cc, Bcc: m.Bcc, Subject: m.Subject, Text: m.Text}
		for _, a := range m.Attachments {
			data, err := base64.StdEncoding.DecodeString(a.Base64)
			if err != nil {
				return nil, err
			}
			input.Attachments = append(input.Attachments, atmail.AttachmentInput{Name: a.Name, MimeType: a.MimeType, Bytes: data})
		}
		sent, err := client.Send(ctx, input, atmail.SendOptions{})
		if err != nil {
			return nil, err
		}
		deliveries := map[string]string{}
		for _, d := range checkpoints.cp.Prepared.Deliveries {
			deliveries[d.Recipient.DID.String()] = d.URI
		}
		return map[string]any{"recordKey": sent.RecordKey, "envelopeCid": sent.EnvelopeCID, "deliveries": deliveries}, nil
	case "receive":
		got, err := client.Receive(ctx, req.URI, atmail.ReceiveOptions{})
		if err != nil {
			return nil, err
		}
		res := map[string]any{"status": got.Status}
		if got.Pair != nil {
			res["recordKey"] = got.Pair.RecordKey
			res["mail"] = got.Pair.Mail
			res["state"] = got.Pair.State
		}
		return res, nil
	}
	return nil, fmt.Errorf("unknown action %q", req.Action)
}
