// Package safehttp builds the HTTP client for fetches from addresses that
// other parties choose: DID documents, PDS endpoints, and records.
//
// Spec §9 requires that such fetches cannot reach private network resources.
// The dialer checks each address after DNS resolution, so a hostname that
// resolves to a private address is refused too. The client follows no
// redirects and ignores proxy settings, which would otherwise bypass the
// check.
package safehttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// DefaultTimeout bounds a whole request (design §11).
const DefaultTimeout = 15 * time.Second

// ErrPrivateAddress reports a refused dial.
var ErrPrivateAddress = errors.New("safehttp: refusing a private network address")

// Config sets up a client. The zero value is the production setting.
type Config struct {
	// AllowPrivate permits private addresses. The e2e network needs it.
	AllowPrivate bool
	// RootCAs, when set, replaces the system roots.
	RootCAs *x509.CertPool
	// Timeout bounds each request. Zero means DefaultTimeout.
	Timeout time.Duration
	// Redirect, when set, rewrites each dial address. Tests use it to send
	// every host to one local server. The address check applies to the
	// rewritten address.
	Redirect func(address string) string
}

// NewClient returns a client for untrusted destinations.
func NewClient(cfg Config) *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			if cfg.AllowPrivate {
				return nil
			}
			return Check(address)
		},
	}
	dial := dialer.DialContext
	if cfg.Redirect != nil {
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, cfg.Redirect(address))
		}
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dial,
			TLSClientConfig:       &tls.Config{RootCAs: cfg.RootCAs, MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		},
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Check returns ErrPrivateAddress when address (host:port, with an IP host)
// is not a public unicast address.
func Check(address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("safehttp: %w", err)
	}
	if blocked(ap.Addr().Unmap()) {
		return fmt.Errorf("%w: %s", ErrPrivateAddress, ap.Addr())
	}
	return nil
}

var (
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	sharedCGNAT = netip.MustParsePrefix("100.64.0.0/10")
)

func blocked(a netip.Addr) bool {
	return !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() ||
		a.IsMulticast() || thisNetwork.Contains(a) || sharedCGNAT.Contains(a)
}
