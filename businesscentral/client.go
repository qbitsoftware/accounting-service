// Package businesscentral is a small client for Microsoft Dynamics 365 Business
// Central (online).
//
// Two of its web APIs are used together, because neither is enough alone:
//
//   - the standard API v2.0 (/api/v2.0/companies({id})/...): customers, sales
//     invoices, credit memos, journals, items, accounts, bank accounts;
//   - the OData V4 web services every environment publishes from the start
//     (/ODataV4/Company('{name}')/...): the customer card's posting groups, the
//     bank account of a journal line, and the customer ledger, none of which
//     v2.0 exposes.
//
// Sign-in is app-only (OAuth client credentials against the customer's own
// Entra tenant); no person's login is involved.
package businesscentral

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultBaseURL     = "https://api.businesscentral.dynamics.com"
	DefaultLoginURL    = "https://login.microsoftonline.com"
	DefaultEnvironment = "Production"

	maxAttempts = 5
	// maxRetryWait bounds how long one Retry-After may hold a request.
	maxRetryWait = 30 * time.Second
	// maxPages stops a runaway nextLink chain; at BC's page size it is far more
	// than any club's window.
	maxPages = 200
	pageSize = 1000
)

// retryUnit scales the wait between attempts; a test shortens it.
var retryUnit = time.Second

type Config struct {
	TenantID     string
	ClientID     string
	ClientSecret string
	Environment  string // "Production", "Sandbox", ...
	Company      string // name or id; may be empty when the environment has one company
	BaseURL      string // tests only
	LoginURL     string // tests only
	HTTPClient   *http.Client
}

type Client struct {
	cfg  Config
	http *http.Client

	mu       sync.Mutex
	token    string
	tokenExp time.Time
	company  *Company
}

func New(cfg Config) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.LoginURL == "" {
		cfg.LoginURL = DefaultLoginURL
	}
	if cfg.Environment == "" {
		cfg.Environment = DefaultEnvironment
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	cfg.LoginURL = strings.TrimRight(cfg.LoginURL, "/")
	h := cfg.HTTPClient
	if h == nil {
		h = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{cfg: cfg, http: h}
}

// APIError is an error answer from Business Central or from the sign-in.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = "request failed"
	}
	return fmt.Sprintf("business central: status %d: %s", e.StatusCode, msg)
}

func StatusOf(err error) int {
	var e *APIError
	if errors.As(err, &e) {
		return e.StatusCode
	}
	return 0
}

// ErrCompanyNotFound: the sign-in works but the configured company does not
// exist (or the app may not see it).
var ErrCompanyNotFound = errors.New("company not found in this Business Central environment")

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.tokenExp) {
		return c.token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"scope":         {"https://api.businesscentral.dynamics.com/.default"},
	}
	u := c.cfg.LoginURL + "/" + url.PathEscape(c.cfg.TenantID) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("business central sign-in: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		status := resp.StatusCode
		if status == http.StatusBadRequest || status == http.StatusOK {
			// Entra answers a wrong tenant or client id with 400; to a caller it
			// is the same thing as a refused key.
			status = http.StatusUnauthorized
		}
		return "", &APIError{StatusCode: status, Code: out.Error, Message: "sign-in refused: " + signInReason(out.Description, out.Error)}
	}
	c.token = out.AccessToken
	c.tokenExp = time.Now().Add(time.Duration(out.ExpiresIn)*time.Second - 2*time.Minute)
	return c.token, nil
}

// signInReason turns Entra's best-known refusals into something a person can
// act on. The AADSTS code stays in the text for a search.
func signInReason(desc, code string) string {
	first, _, _ := strings.Cut(desc, "\n")
	first = strings.TrimSpace(strings.TrimSuffix(first, "\r"))
	switch {
	case strings.Contains(desc, "AADSTS7000222"):
		return "the client secret has expired; create a new one in Entra (AADSTS7000222)"
	case strings.Contains(desc, "AADSTS7000215"):
		return "the client secret is wrong; copy the secret's value, not its ID (AADSTS7000215)"
	case strings.Contains(desc, "AADSTS700016"):
		return "the application (client) ID does not exist in this tenant (AADSTS700016)"
	case strings.Contains(desc, "AADSTS90002"), strings.Contains(desc, "AADSTS900023"):
		return "the directory (tenant) ID does not exist (AADSTS90002)"
	case first != "":
		return first
	}
	return code
}

func (c *Client) envURL() string {
	return c.cfg.BaseURL + "/v2.0/" + url.PathEscape(c.cfg.TenantID) + "/" + url.PathEscape(c.cfg.Environment)
}

// do sends one request, retrying what is safe to retry: a 429 (Business Central
// did not run it) and a collision (two writes met in one table, and this one was
// rolled back whole) for any request, a gateway failure only for a read.
func (c *Client) do(ctx context.Context, method, rawURL string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 1; ; attempt++ {
		err := c.once(ctx, method, rawURL, payload, out)
		if err == nil {
			return nil
		}
		var api *APIError
		if !errors.As(err, &api) || attempt >= maxAttempts {
			return err
		}
		if api.StatusCode == http.StatusUnauthorized && attempt == 1 && !strings.HasPrefix(api.Message, "sign-in refused") {
			c.mu.Lock()
			c.token = ""
			c.mu.Unlock()
			continue
		}
		gateway := api.StatusCode == http.StatusBadGateway || api.StatusCode == http.StatusServiceUnavailable || api.StatusCode == http.StatusGatewayTimeout
		if api.StatusCode != http.StatusTooManyRequests && !collided(api) && !(gateway && method == http.MethodGet) {
			return err
		}
		wait := api.RetryAfter
		if wait <= 0 {
			// Spread out, or the two that collided collide again.
			wait = time.Duration(attempt*attempt)*retryUnit/2 + rand.N(time.Duration(attempt)*retryUnit)
		}
		if wait > maxRetryWait {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// collided: another write held the table and this one was rolled back whole.
// Business Central says so with a 409, or with a 400 whose text names a deadlock.
func collided(e *APIError) bool {
	return e.StatusCode == http.StatusConflict ||
		e.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(e.Message), "deadlock")
}

func (c *Client) once(ctx context.Context, method, rawURL string, payload []byte, out any) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodGet {
		// Business Central puts up to 20,000 rows in one answer, about 3 ms each,
		// which outlasts an ordinary request timeout. Smaller pages do not.
		req.Header.Set("Prefer", "odata.maxpagesize="+strconv.Itoa(pageSize))
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	} else if method == http.MethodPost {
		req.ContentLength = 0
	}
	if method == http.MethodPatch || method == http.MethodDelete {
		req.Header.Set("If-Match", "*")
	}
	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("business central: send request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("business central: read answer: %w", err)
	}
	// The path only: a filter carries e-mail addresses.
	slog.Info("business central request", "method", method, "path", req.URL.Path, "status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds())
	if resp.StatusCode >= 400 {
		e := &APIError{StatusCode: resp.StatusCode}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &body) == nil {
			e.Code = body.Error.Code
			msg, _, _ := strings.Cut(body.Error.Message, "CorrelationId:")
			e.Message = strings.TrimSpace(msg)
		}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			e.RetryAfter = time.Duration(s) * time.Second
		}
		return e
	}
	if b, ok := out.(*[]byte); ok {
		*b = raw
		return nil
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("business central: decode answer: %w", err)
	}
	return nil
}

// Companies lists the companies of the environment.
func (c *Client) Companies(ctx context.Context) ([]Company, error) {
	return list[Company](ctx, c, c.envURL()+"/api/v2.0/companies", nil)
}

// ResolveCompany finds the configured company, once per client.
func (c *Client) ResolveCompany(ctx context.Context) (*Company, error) {
	c.mu.Lock()
	got := c.company
	c.mu.Unlock()
	if got != nil {
		return got, nil
	}
	all, err := c.Companies(ctx)
	if err != nil {
		return nil, err
	}
	want := strings.TrimSpace(c.cfg.Company)
	var names []string
	for i := range all {
		co := &all[i]
		names = append(names, co.Name)
		// A company without a display name answers "" there, so an unnamed one is
		// never matched by name: with two companies it would be whichever came first.
		match := len(all) == 1
		if want != "" {
			match = strings.EqualFold(co.ID, want) || strings.EqualFold(co.Name, want) || strings.EqualFold(co.DisplayName, want)
		}
		if match {
			c.mu.Lock()
			c.company = co
			c.mu.Unlock()
			return co, nil
		}
	}
	if want == "" {
		return nil, fmt.Errorf("%w: name one of: %s", ErrCompanyNotFound, strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("%w: %q (found: %s)", ErrCompanyNotFound, want, strings.Join(names, ", "))
}

// api is a v2.0 address inside the company.
func (c *Client) api(ctx context.Context, path string) (string, error) {
	co, err := c.ResolveCompany(ctx)
	if err != nil {
		return "", err
	}
	return c.envURL() + "/api/v2.0/companies(" + co.ID + ")/" + path, nil
}

// odata is an OData V4 web service address inside the company.
func (c *Client) odata(ctx context.Context, path string) (string, error) {
	co, err := c.ResolveCompany(ctx)
	if err != nil {
		return "", err
	}
	return c.envURL() + "/ODataV4/Company('" + url.PathEscape(strings.ReplaceAll(co.Name, "'", "''")) + "')/" + path, nil
}

type addr func(context.Context, string) (string, error)

func (c *Client) send(ctx context.Context, a addr, method, path string, body, out any) error {
	u, err := a(ctx, path)
	if err != nil {
		return err
	}
	return c.do(ctx, method, u, body, out)
}

func listAt[T any](ctx context.Context, c *Client, a addr, path string, q url.Values) ([]T, error) {
	u, err := a(ctx, path)
	if err != nil {
		return nil, err
	}
	return list[T](ctx, c, u, q)
}

// list reads every page. A read that cannot be finished fails; it never
// answers a part that looks whole.
func list[T any](ctx context.Context, c *Client, u string, q url.Values) ([]T, error) {
	if len(q) > 0 {
		// OData wants %20, not +, for a space.
		u += "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
	}
	out := []T{}
	for page := 0; u != ""; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("business central: list did not end after %d pages", maxPages)
		}
		var res struct {
			Value []T    `json:"value"`
			Next  string `json:"@odata.nextLink"`
		}
		if err := c.do(ctx, http.MethodGet, u, nil, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Value...)
		if res.Next != "" && !strings.HasPrefix(res.Next, c.cfg.BaseURL+"/") {
			return nil, errors.New("business central: next page points at another host")
		}
		u = res.Next
	}
	return out, nil
}

func filter(f string) url.Values { return url.Values{"$filter": {f}} }

// Quote makes a string literal for an OData filter.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
