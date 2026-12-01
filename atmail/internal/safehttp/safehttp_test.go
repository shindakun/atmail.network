package safehttp

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheck(t *testing.T) {
	blocked := []string{
		"127.0.0.1:443", "[::1]:443", "10.1.2.3:443", "172.16.0.1:443", "192.168.1.1:443",
		"169.254.169.254:80", "[fe80::1]:443", "[fc00::1]:443", "0.0.0.0:443", "[::]:443",
		"100.64.0.1:443", "224.0.0.1:443", "[ff02::1]:443", "[::ffff:127.0.0.1]:443", "[::ffff:10.0.0.1]:443",
	}
	for _, a := range blocked {
		if err := Check(a); !errors.Is(err, ErrPrivateAddress) {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, a := range []string{"1.1.1.1:443", "[2606:4700:4700::1111]:443", "100.128.0.1:443"} {
		if err := Check(a); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	if err := Check("not-an-address"); err == nil || errors.Is(err, ErrPrivateAddress) {
		t.Errorf("unparseable: %v", err)
	}
}

// get fetches url and closes any body; the tests need only the error.
func get(c *http.Client, url string) error {
	resp, err := c.Get(url)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()

	if err := get(NewClient(Config{}), srv.URL); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("loopback allowed: %v", err)
	}
	resp, err := NewClient(Config{AllowPrivate: true}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("followed the redirect: %d", resp.StatusCode)
	}
	// Redirect rewrites the address, and the check applies to the result.
	c := NewClient(Config{Redirect: func(string) string { return srv.Listener.Addr().String() }})
	if err := get(c, "http://example.com/"); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("redirected dial not checked: %v", err)
	}
	if NewClient(Config{}).Timeout != DefaultTimeout {
		t.Fatal("default timeout not set")
	}
}
