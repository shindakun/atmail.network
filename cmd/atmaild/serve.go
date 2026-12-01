package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"

	"github.com/shindakun/atmail.network/internal/auth"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/internal/db"
	"github.com/shindakun/atmail.network/internal/pwsession"
	"github.com/shindakun/atmail.network/internal/safehttp"
	"github.com/shindakun/atmail.network/internal/server"
)

// devAccount is one entry of the -dev-accounts file. Dev accounts log in with
// a password until OAuth arrives in M4 (docs/0005-m3-plan.md §2).
type devAccount struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	DID      string `json:"did"`
	PDS      string `json:"pds"`      // Display name of the host, e.g. pds-a.
	Endpoint string `json:"endpoint"` // https://pds-a.test
	Password string `json:"password"`
	Mailbox  string `json:"mailbox"`
	Store    string `json:"store"`
	// Source, when set, goes in x-atmail-client on session requests, so the
	// e2e gateway can route faults to this account.
	Source string `json:"source"`
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", ":4173", "listen address")
	origin := fs.String("origin", "http://127.0.0.1:4173", "browser origin; Host and Origin must match it")
	dbPath := fs.String("db", "atmaild.db", "SQLite database path")
	devAccounts := fs.String("dev-accounts", "", "JSON file of password accounts (development only)")
	ui := fs.String("ui", "", "directory of the built UI")
	caFile := fs.String("ca-file", "", "PEM file of root CAs that replace the system roots")
	allowPrivate := fs.Bool("allow-private", false, "allow private network addresses (test networks only)")
	poll := fs.Duration("poll", 30*time.Second, "mailbox poll interval; 0 disables polling")
	logErrors := fs.Bool("log-errors", false, "log error text, which can name Bcc recipients (test networks only)")
	keyFile := fs.String("key-file", "", "session key file for OAuth mode (atmaild keygen)")
	clientKey := fs.String("client-key", "", "OAuth client key file, for an https origin (atmaild keygen)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	originURL, err := url.Parse(*origin)
	if err != nil || (originURL.Scheme == "http" && originURL.Port() == "") || (originURL.Scheme != "http" && originURL.Scheme != "https") {
		return fmt.Errorf("-origin must be https://host or http://127.0.0.1:port: %q", *origin)
	}
	if *devAccounts == "" && *keyFile == "" {
		return errors.New("serve needs -dev-accounts, or -key-file for OAuth mode")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	net, err := networkConfig(*caFile, *allowPrivate)
	if err != nil {
		return err
	}
	database, err := db.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = database.Close() }()

	cfg := server.Config{Origin: originURL, UI: *ui, DB: database, Logger: log, LogErrors: *logErrors}
	var accounts []devAccount
	var oauthMode *oauthAuth
	if *devAccounts != "" {
		raw, err := os.ReadFile(*devAccounts)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &accounts); err != nil {
			return fmt.Errorf("%s: %w", *devAccounts, err)
		}
	} else {
		if oauthMode, err = newOAuthMode(originURL, *keyFile, *clientKey, database, net, log); err != nil {
			return err
		}
		cfg.Auth = oauthMode
	}
	srv := server.New(cfg, instanceID())
	httpServer := &http.Server{
		Addr: *addr, Handler: srv,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.ListenAndServe() }()
	log.Info("listening", "addr", *addr, "origin", originURL.String())

	if oauthMode != nil {
		srv.SetReady(nil)
		log.Info("ready", "mode", "oauth")
		go expire(ctx, database, log)
		if *poll > 0 {
			go pollAll(ctx, srv, oauthMode.Active, *poll, log)
		}
	} else if profiles, err := start(ctx, accounts, net, database, log); err != nil {
		srv.SetFailed("The temporary workspace could not start. Check the atmaild logs.")
		log.Error("startup failed", "err", err)
	} else {
		srv.SetReady(profiles)
		log.Info("ready", "accounts", len(profiles))
		go expire(ctx, database, log)
		if *poll > 0 {
			go pollAll(ctx, srv, func(context.Context) []*server.Profile { return profiles }, *poll, log)
		}
	}

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = httpServer.Shutdown(shutdown)
	srv.Wait()
	return err
}

// start logs in every account and builds its client. A PDS that is still
// starting gets retries for a minute.
func start(ctx context.Context, accounts []devAccount, net atmail.NetworkConfig, database *db.DB, log *slog.Logger) ([]*server.Profile, error) {
	httpClient := safehttp.NewClient(safehttp.Config{AllowPrivate: net.AllowPrivate, RootCAs: net.RootCAs})
	operated := map[syntax.DID]bool{}
	for _, a := range accounts {
		operated[syntax.DID(a.DID)] = true
	}
	var profiles []*server.Profile
	for _, a := range accounts {
		var session *pwsession.Session
		var err error
		for attempt := 0; ; attempt++ {
			session, err = pwsession.Login(ctx, httpClient, a.Endpoint, a.DID, a.Password)
			if err == nil || attempt == 30 || ctx.Err() != nil {
				break
			}
			log.Info("login retry", "account", a.ID, "attempt", attempt+1)
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			return nil, fmt.Errorf("login %s: %w", a.ID, err)
		}
		if a.Source != "" {
			session.Extra = http.Header{"X-Atmail-Client": {a.Source}}
		}
		acct := db.Account{ID: a.ID, DID: syntax.DID(a.DID), Mailbox: syntax.SpaceRef(a.Mailbox), Store: syntax.SpaceRef(a.Store)}
		if err := database.PutAccount(ctx, acct); err != nil {
			return nil, err
		}
		progress := database.Progress()
		id := a.ID
		client, err := atmail.New(atmail.Config{
			Session: session, Mailbox: acct.Mailbox, Store: acct.Store, Network: net,
			Progress: progress, Mirrors: progress,
			Admission: atmail.Admission{
				Blocked: func(ctx context.Context, d syntax.DID) (bool, error) {
					st, err := database.SenderStatus(ctx, id, d)
					return st == db.SenderBlocked, err
				},
				// Senders this server operates and senders the account knows
				// import; others are screened (docs/0007 §7).
				Known: func(ctx context.Context, d syntax.DID) (bool, error) {
					if operated[d] {
						return true, nil
					}
					st, err := database.SenderStatus(ctx, id, d)
					return st == db.SenderKnown, err
				},
				WriterBudget: 500,
			},
		})
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, &server.Profile{
			Account: server.Account{ID: a.ID, Name: a.Name, DID: a.DID, PDS: a.PDS},
			Mail:    knownOnSend{Client: client, db: database, account: a.ID},
		})
	}
	return profiles, nil
}

// knownOnSend marks a message's recipients as known senders after it is
// sent, so their replies import without screening.
type knownOnSend struct {
	*atmail.Client
	db      *db.DB
	account string
}

func (k knownOnSend) remember(ctx context.Context, to []string) {
	for _, d := range to {
		if did, err := syntax.ParseDID(d); err == nil {
			_ = k.db.SetSender(ctx, k.account, did, db.SenderKnown)
		}
	}
}

func (k knownOnSend) Send(ctx context.Context, in atmail.ComposeInput, opts atmail.SendOptions) (*atmail.SentMessage, error) {
	k.remember(ctx, append(append(append([]string{}, in.To...), in.Cc...), in.Bcc...))
	return k.Client.Send(ctx, in, opts)
}

func (k knownOnSend) Reply(ctx context.Context, key string, in atmail.ComposeInput, opts atmail.SendOptions) (*atmail.SentMessage, error) {
	k.remember(ctx, append(append(append([]string{}, in.To...), in.Cc...), in.Bcc...))
	return k.Client.Reply(ctx, key, in, opts)
}

// pollAll syncs every mailbox on an interval. The UI's sync requests share a
// pass in progress.
func pollAll(ctx context.Context, srv *server.Server, profiles func(context.Context) []*server.Profile, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	// At most pollConcurrency accounts sync at a time (D6).
	slots := make(chan struct{}, pollConcurrency)
	for {
		var wg sync.WaitGroup
		for _, p := range profiles(ctx) {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots }()
				defer wg.Done()
				if err := srv.Sync(ctx, p); err != nil && ctx.Err() == nil {
					log.Warn("poll", srv.LogAttrs(err, "account", p.Account.ID)...)
				}
			}()
		}
		wg.Wait()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// expire deletes send requests unchanged for 7 days (design §9.2).
func expire(ctx context.Context, database *db.DB, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := database.ExpireRequests(ctx, 7*24*time.Hour); err != nil && ctx.Err() == nil {
			log.Error("expire sends", "err", err)
		} else if n > 0 {
			log.Info("expired sends", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func instanceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// networkConfig builds the network settings from the -ca-file and
// -allow-private flags.
func networkConfig(caFile string, allowPrivate bool) (atmail.NetworkConfig, error) {
	net := atmail.NetworkConfig{AllowPrivate: allowPrivate}
	if caFile == "" {
		return net, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return net, err
	}
	net.RootCAs = x509.NewCertPool()
	if !net.RootCAs.AppendCertsFromPEM(pem) {
		return net, fmt.Errorf("%s holds no certificates", caFile)
	}
	return net, nil
}

// pollConcurrency is how many accounts sync at a time (docs/0008-m4-plan.md D6).
const pollConcurrency = 8

// newOAuthMode loads the keys and builds the OAuth authenticator.
func newOAuthMode(origin *url.URL, keyFile, clientKeyFile string, database *db.DB, net atmail.NetworkConfig, log *slog.Logger) (*oauthAuth, error) {
	seal, err := auth.LoadKey(keyFile)
	if err != nil {
		return nil, err
	}
	httpClient := safehttp.NewClient(safehttp.Config{AllowPrivate: net.AllowPrivate, RootCAs: net.RootCAs})
	dir := &identity.BaseDirectory{HTTPClient: *httpClient, PLCURL: identity.DefaultPLCURL}
	cfg := auth.LoginConfig{Origin: origin, Store: auth.NewStore(database, seal), HTTP: httpClient, Directory: dir}
	if clientKeyFile != "" {
		if cfg.ClientKey, err = auth.LoadClientKey(clientKeyFile); err != nil {
			return nil, err
		}
	}
	login, err := auth.NewLogin(cfg)
	if err != nil {
		return nil, err
	}
	return newOAuthAuth(login, database, dir, net, log), nil
}
