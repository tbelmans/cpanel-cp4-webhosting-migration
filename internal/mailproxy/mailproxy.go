// Package mailproxy talks to Xenius' mail proxy API (mailproxy1.xenius.be):
// it puts a customer's mail.<domain> on the proxy, which answers for that
// name with its own certificate and passes IMAP, POP3 and SMTP on to the
// new mail servers. The name must point at the proxy first: the proxy
// checks it with public DNS and gets its certificate over HTTP.
//
// The API is synchronous, does one operation at a time (409 busy) and is
// idempotent: a name that is on the proxy already answers 200
// already_exists. The token is sent in a header and never appears in an
// error.
package mailproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is the proxy API.
type Client struct {
	URL   string // e.g. https://mailproxy1.xenius.be/api/v1
	Token string
	HTTP  *http.Client
}

// New is a client for the API at url.
func New(url, token string) *Client {
	// The API may take up to 960 s (certificate issue); callers bound it
	// with their context.
	return &Client{URL: strings.TrimSuffix(url, "/"), Token: token, HTTP: &http.Client{}}
}

var (
	// ErrBusy: another operation runs on the proxy; try again later.
	ErrBusy = errors.New("the mail proxy is busy with another operation")
	// ErrDNS: the name does not point at the proxy yet (as public DNS
	// sees it); try again once it does.
	ErrDNS = errors.New("the name does not point at the mail proxy yet")
)

// Service is one of the six TLS services the proxy tests for a name.
type Service struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
	Success bool   `json:"success"`
}

type answer struct {
	Success   bool      `json:"success"`
	Status    string    `json:"status"`
	Action    string    `json:"action"`
	ErrorCode string    `json:"error_code"`
	Error     string    `json:"error"`
	Detail    any       `json:"detail"`
	Services  []Service `json:"services"`
}

// Provision puts host (mail.<domain>) on the proxy. It returns what the
// proxy did: "created", or "already_exists" when it was there. An error
// wraps ErrBusy or ErrDNS when trying again later can help.
func (c *Client) Provision(ctx context.Context, host string) (string, error) {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || strings.ContainsAny(host, " /?#@\"'") {
		return "", fmt.Errorf("invalid host name %q", host)
	}
	body, _ := json.Marshal(map[string]string{"hostname": host})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/domains", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// The outcome is unknown after a timeout: the next call finds out
		// (it is idempotent).
		return "", fmt.Errorf("mail proxy: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var a answer
	jsonErr := json.Unmarshal(raw, &a)
	why := a.Error
	if why == "" && a.Detail != nil {
		why = fmt.Sprint(a.Detail)
	}
	if why == "" && jsonErr != nil {
		why = clip(strings.TrimSpace(string(raw)), 200)
	}
	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated:
		if jsonErr != nil || !a.Success {
			return "", fmt.Errorf("mail proxy: HTTP %d without success: %s", resp.StatusCode, why)
		}
		for _, s := range a.Services {
			if !s.Success {
				return "", fmt.Errorf("mail proxy: %s on port %d does not work for %s", s.Service, s.Port, host)
			}
		}
		if a.Action == "" {
			a.Action = "active"
		}
		return a.Action, nil
	case resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusTooManyRequests:
		return "", fmt.Errorf("%w (HTTP %d)", ErrBusy, resp.StatusCode)
	case resp.StatusCode == http.StatusUnprocessableEntity && a.ErrorCode == "dns_validation_failed":
		return "", fmt.Errorf("%w: %s", ErrDNS, why)
	case resp.StatusCode == http.StatusUnauthorized:
		return "", fmt.Errorf("mail proxy: the token was refused (HTTP 401)")
	case resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("mail proxy: this host may not call the API (HTTP 403): its address must be on the proxy's allowlist")
	}
	return "", fmt.Errorf("mail proxy: HTTP %d %s: %s", resp.StatusCode, a.ErrorCode, why)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Timeout bounds one provisioning call; a timeout leaves the outcome
// unknown, and the next (idempotent) call settles it.
const Timeout = 5 * time.Minute
