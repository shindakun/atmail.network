// Package oauthtest signs in and consents on an atproto OAuth authorization
// server without a browser, for tests. It calls the same API the
// authorization page calls (docs/0008-m4-plan.md §6).
package oauthtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
)

const apiPrefix = "/@atproto/oauth-provider/~api"

// Approve loads authorizeURL, signs in as identifier, consents, and returns
// the callback query (code, state, iss). client must not have a cookie jar;
// Approve sets its own.
func Approve(ctx context.Context, client *http.Client, authorizeURL, identifier, password string) (url.Values, error) {
	page, err := url.Parse(authorizeURL)
	if err != nil {
		return nil, err
	}
	jar, _ := cookiejar.New(nil)
	c := *client
	c.Jar = jar
	// The client follows no redirects, so follow same-origin ones here.
	for hops := 0; ; hops++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, page.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Sec-Fetch-Dest", "document")
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			break
		}
		next, err := page.Parse(resp.Header.Get("Location"))
		if resp.StatusCode/100 != 3 || err != nil || hops == 5 {
			return nil, fmt.Errorf("oauthtest: authorize page: HTTP %d", resp.StatusCode)
		}
		if next.Host != page.Host {
			return nil, fmt.Errorf("oauthtest: authorize page redirects away: %s", next.String())
		}
		page = next
	}

	var signIn struct {
		Account struct {
			DID string `json:"did"`
		} `json:"account"`
		EphemeralToken string `json:"ephemeralToken"`
	}
	if err := call(ctx, &c, page, "/sign-in", "", map[string]any{"locale": "en", "identifier": identifier, "password": password}, &signIn); err != nil {
		return nil, err
	}
	if signIn.Account.DID == "" || signIn.EphemeralToken == "" {
		return nil, errors.New("oauthtest: sign-in returned no account or token")
	}
	var consent struct {
		URL string `json:"url"`
	}
	if err := call(ctx, &c, page, "/consent", signIn.EphemeralToken, map[string]any{"did": signIn.Account.DID}, &consent); err != nil {
		return nil, err
	}
	redirect, err := url.Parse(consent.URL)
	if err != nil {
		return nil, err
	}
	q := redirect.Query()
	if q.Get("code") == "" {
		// Some servers return the response in the fragment.
		if f, err := url.ParseQuery(redirect.Fragment); err == nil && f.Get("code") != "" {
			q = f
		}
	}
	if q.Get("error") != "" {
		return nil, fmt.Errorf("oauthtest: consent: %s: %s", q.Get("error"), q.Get("error_description"))
	}
	if q.Get("code") == "" {
		return nil, fmt.Errorf("oauthtest: consent redirect has no code: %s", consent.URL)
	}
	return q, nil
}

// call posts to the provider API as the authorization page does.
func call(ctx context.Context, c *http.Client, page *url.URL, endpoint, bearer string, body, out any) error {
	origin := page.Scheme + "://" + page.Host
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+apiPrefix+endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	var csrf string
	for _, ck := range c.Jar.Cookies(page) {
		if ck.Name == "csrf-token" {
			csrf = ck.Value
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", page.String())
	req.Header.Set("Sec-Fetch-Mode", "same-origin")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("X-Csrf-Token", csrf)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oauthtest: %s: HTTP %d: %s", endpoint, resp.StatusCode, data)
	}
	return json.Unmarshal(data, out)
}
