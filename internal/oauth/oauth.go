// Package oauth talks to Claude's OAuth token, usage and profile endpoints.
package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

const (
	ClientID   = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	BetaHeader = "oauth-2025-04-20"
)

const (
	DefaultTokenURL = "https://platform.claude.com/v1/oauth/token"
	DefaultAPIBase  = "https://api.anthropic.com"
)

// defaultHTTP never follows redirects: a 307/308 would send the refresh token body to wherever it points.
var defaultHTTP = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// New returns a Client with production URLs and a 30s timeout.
func New(version string) *Client {
	return &Client{HTTP: defaultHTTP, TokenURL: DefaultTokenURL, APIBase: DefaultAPIBase, Version: version}
}

// ErrUnauthorized: the API rejected the access token (HTTP 401).
var ErrUnauthorized = errors.New("access token rejected (HTTP 401)")

var ErrRefreshDead = errors.New("refresh token rejected (invalid_grant)")

// RateLimitedError: the API answered HTTP 429. RetryAfter is the Retry-After wait, 0 when absent or unreadable.
type RateLimitedError struct{ RetryAfter time.Duration }

func (RateLimitedError) Error() string { return "HTTP 429" }

// maxRetryAfter caps a Retry-After wait, so a bogus value can't silence an account for a day. The usage endpoint's own
// block lasts about an hour, and asking during it gets nothing.
const maxRetryAfter = 2 * time.Hour

// retryAfter parses a Retry-After value: delay seconds or an HTTP-date, capped at maxRetryAfter.
func retryAfter(v string, now time.Time) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		return min(max(time.Duration(n)*time.Second, 0), maxRetryAfter)
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(max(t.Sub(now), 0), maxRetryAfter)
	}
	return 0
}

// defaultExpiresIn stands in for a token reply without expires_in; 0 would make the token count as expired and
// refresh (rotating the refresh token) on every poll.
const defaultExpiresIn = 3600

// Creds mirrors Claude Code's claudeAiOauth object. Raw is the full object, round-tripped untouched except refreshed fields.
type Creds struct {
	AccessToken, RefreshToken string
	ExpiresAt                 int64 // epoch ms
	Raw                       map[string]any
}

type Client struct {
	HTTP                       *http.Client
	TokenURL, APIBase, Version string
}

func NeedsRefresh(cr Creds, now time.Time) bool {
	return cr.ExpiresAt-now.UnixMilli() < (5 * time.Minute).Milliseconds()
}

func (c *Client) do(req *http.Request) ([]byte, int, http.Header, error) {
	req.Header.Set("User-Agent", "baton/"+c.Version)
	h := c.HTTP
	if h == nil {
		h = defaultHTTP
	}
	resp, err := h.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return b, resp.StatusCode, resp.Header, err
}

func (c *Client) get(ctx context.Context, path, access string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.APIBase+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("anthropic-beta", BetaHeader)
	b, code, h, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if code == 401 {
		return nil, fmt.Errorf("GET %s: %w", path, ErrUnauthorized)
	}
	if code == 429 {
		return nil, fmt.Errorf("GET %s: %w", path, RateLimitedError{retryAfter(h.Get("Retry-After"), time.Now())})
	}
	if code != 200 {
		return nil, fmt.Errorf("GET %s: HTTP %d", path, code)
	}
	return b, nil
}

func (c *Client) Refresh(ctx context.Context, cr Creds) (Creds, error) {
	body, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": cr.RefreshToken, "client_id": ClientID})
	req, err := http.NewRequestWithContext(ctx, "POST", c.TokenURL, bytes.NewReader(body))
	if err != nil {
		return cr, err
	}
	req.Header.Set("Content-Type", "application/json")
	b, code, _, err := c.do(req)
	if err != nil {
		return cr, err
	}
	if code == 401 {
		return cr, ErrRefreshDead
	}
	if code == 400 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error == "invalid_grant" {
			return cr, ErrRefreshDead
		}
		return cr, errors.New("refresh: HTTP 400")
	}
	if code != 200 {
		return cr, fmt.Errorf("refresh: HTTP %d", code)
	}
	var r struct {
		AccessToken  string `json:"access_token"`
		ExpiresIn    int64  `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(b, &r); err != nil || r.AccessToken == "" {
		return cr, errors.New("refresh: malformed response")
	}
	if r.ExpiresIn <= 0 {
		r.ExpiresIn = defaultExpiresIn
	}
	out := Creds{AccessToken: r.AccessToken, RefreshToken: cr.RefreshToken,
		ExpiresAt: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second).UnixMilli(), Raw: maps.Clone(cr.Raw)}
	if out.Raw == nil {
		out.Raw = map[string]any{}
	}
	if r.RefreshToken != "" {
		out.RefreshToken = r.RefreshToken
	}
	out.Raw["accessToken"], out.Raw["refreshToken"], out.Raw["expiresAt"] = out.AccessToken, out.RefreshToken, float64(out.ExpiresAt)
	if r.Scope != "" {
		out.Raw["scopes"] = strings.Fields(r.Scope)
	}
	return out, nil
}

type window struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

// errNoNumbers: an answer without the numbers must not pass for 0%, or replace the last real reading.
var errNoNumbers = errors.New("usage: the answer has no numbers")

// toState returns nil for a window the account doesn't have; unknown means it has one, but the answer lacks its number.
func (w *window) toState() (sw *state.Window, unknown bool) {
	if w == nil {
		return nil, false
	}
	if w.Utilization == nil {
		return nil, true
	}
	return &state.Window{Pct: *w.Utilization, ResetsAt: resetTime(w.ResetsAt)}, false
}

func resetTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s) // absent/bad -> zero time
	return t
}

func (c *Client) Usage(ctx context.Context, access string) (state.Usage, error) {
	b, err := c.get(ctx, "/api/oauth/usage", access)
	if err != nil {
		return state.Usage{}, err
	}
	var raw struct {
		FiveHour *window `json:"five_hour"`
		SevenDay *window `json:"seven_day"`
		Limits   any     `json:"limits"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return state.Usage{}, errors.New("usage: malformed response")
	}
	u := state.Usage{Models: modelLimits(raw.Limits), FetchedAt: time.Now()}
	u.FiveHour, u.FiveHourUnknown = raw.FiveHour.toState()
	u.SevenDay, u.SevenDayUnknown = raw.SevenDay.toState()
	if u.FiveHour == nil && u.SevenDay == nil && len(u.Models) == 0 {
		// An account without limits says so: both windows are there, as null
		var keys map[string]json.RawMessage
		_ = json.Unmarshal(b, &keys) // read above already
		if string(keys["five_hour"]) != "null" || string(keys["seven_day"]) != "null" {
			return state.Usage{}, errNoNumbers
		}
	}
	u.Limited = (u.FiveHour != nil && u.FiveHour.Pct >= 100) || (u.SevenDay != nil && u.SevenDay.Pct >= 100)
	return u, nil
}

// modelLimits picks the weekly limits of single models out of the answer's limits. What it doesn't know is skipped:
// the main windows must stay readable when this newer part changes.
func modelLimits(limits any) (out []state.Model) {
	list, _ := limits.([]any)
	for _, x := range list {
		l, _ := x.(map[string]any)
		scope, _ := l["scope"].(map[string]any)
		model, _ := scope["model"].(map[string]any)
		name, _ := model["display_name"].(string)
		pct, ok := l["percent"].(float64)
		if l["kind"] != "weekly_scoped" || name == "" || !ok {
			continue
		}
		reset, _ := l["resets_at"].(string)
		out = append(out, state.Model{Name: name, Window: state.Window{Pct: pct, ResetsAt: resetTime(reset)}})
	}
	return out
}

func (c *Client) Profile(ctx context.Context, access string) (email, accountUUID, orgUUID, orgName string, err error) {
	b, err := c.get(ctx, "/api/oauth/profile", access)
	if err != nil {
		return
	}
	var r struct {
		Account struct{ UUID, Email string } `json:"account"`
		Org     struct{ UUID, Name string }  `json:"organization"`
	}
	if err = json.Unmarshal(b, &r); err != nil {
		err = errors.New("profile: malformed response")
		return
	}
	return r.Account.Email, r.Account.UUID, r.Org.UUID, r.Org.Name, nil
}
