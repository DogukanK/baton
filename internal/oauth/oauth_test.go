package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/state"
)

func newClient(h http.Handler) (*Client, *httptest.Server) {
	s := httptest.NewServer(h)
	return &Client{HTTP: s.Client(), TokenURL: s.URL + "/v1/oauth/token", APIBase: s.URL, Version: "9.9"}, s
}

func TestRefreshUpdatesTokensAndKeepsRaw(t *testing.T) {
	var got map[string]string
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"access_token":"new-a","expires_in":3600,"refresh_token":"new-r","scope":"user:inference user:profile"}`))
	}))
	defer s.Close()
	cr := Creds{AccessToken: "old-a", RefreshToken: "old-r", Raw: map[string]any{
		"accessToken": "old-a", "refreshToken": "old-r", "expiresAt": float64(1), "subscriptionType": "max", "unknownKey": map[string]any{"x": 1.0},
	}}
	before := time.Now()
	out, err := c.Refresh(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if got["grant_type"] != "refresh_token" || got["refresh_token"] != "old-r" || got["client_id"] != ClientID {
		t.Fatalf("bad request body %v", got)
	}
	if out.AccessToken != "new-a" || out.RefreshToken != "new-r" {
		t.Fatalf("tokens not updated: %+v", out)
	}
	lo, hi := before.Add(time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli()
	if out.ExpiresAt < lo || out.ExpiresAt > hi {
		t.Fatalf("expiresAt %d not in [%d,%d]", out.ExpiresAt, lo, hi)
	}
	if out.Raw["accessToken"] != "new-a" || out.Raw["refreshToken"] != "new-r" || out.Raw["expiresAt"] != float64(out.ExpiresAt) {
		t.Fatalf("raw not updated: %v", out.Raw)
	}
	if out.Raw["subscriptionType"] != "max" || out.Raw["unknownKey"] == nil {
		t.Fatalf("raw lost keys: %v", out.Raw)
	}
	if sc, _ := out.Raw["scopes"].([]string); len(sc) != 2 || sc[1] != "user:profile" {
		t.Fatalf("scopes: %v", out.Raw["scopes"])
	}
	if cr.Raw["accessToken"] != "old-a" {
		t.Fatal("input Raw mutated")
	}
}

func TestRefreshKeepsRefreshTokenWhenNotRotated(t *testing.T) {
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"n","expires_in":10}`))
	}))
	defer s.Close()
	out, err := c.Refresh(context.Background(), Creds{RefreshToken: "r", Raw: map[string]any{"scopes": []any{"a"}}})
	if err != nil || out.RefreshToken != "r" || out.Raw["refreshToken"] != "r" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestRefreshInvalidGrantIsDead(t *testing.T) {
	for _, code := range []int{400, 401} {
		c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			if code == 400 {
				w.Write([]byte(`{"error":"invalid_grant"}`))
			}
		}))
		_, err := c.Refresh(context.Background(), Creds{RefreshToken: "r"})
		s.Close()
		if !errors.Is(err, ErrRefreshDead) {
			t.Fatalf("code %d: want ErrRefreshDead, got %v", code, err)
		}
	}
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer s.Close()
	if _, err := c.Refresh(context.Background(), Creds{}); err == nil || errors.Is(err, ErrRefreshDead) {
		t.Fatalf("500 must be a plain error, got %v", err)
	}
}

func TestRefresh400OtherIsNotDead(t *testing.T) {
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"invalid_request"}`))
	}))
	defer s.Close()
	if _, err := c.Refresh(context.Background(), Creds{RefreshToken: "r"}); err == nil || errors.Is(err, ErrRefreshDead) {
		t.Fatalf("want plain error, got %v", err)
	}
}

func TestNewDefaultsAndNilHTTP(t *testing.T) {
	c := New("1")
	if c.TokenURL != DefaultTokenURL || c.APIBase != DefaultAPIBase || c.HTTP.Timeout != 30*time.Second {
		t.Fatalf("%+v", c)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"five_hour":{"utilization":1}}`)) }))
	defer s.Close()
	if _, err := (&Client{APIBase: s.URL}).Usage(context.Background(), "t"); err != nil {
		t.Fatal(err)
	}
}

func TestUsageParses(t *testing.T) {
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"five_hour":{"utilization":42.0,"resets_at":"2026-12-06T10:00:00Z"},"seven_day":{"utilization":13.0,"resets_at":null},"seven_day_opus":{"utilization":99}}`))
	}))
	defer s.Close()
	u, err := c.Usage(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if u.FiveHour == nil || u.FiveHour.Pct != 42 || !u.FiveHour.ResetsAt.Equal(time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("5h: %+v", u.FiveHour)
	}
	if u.SevenDay == nil || u.SevenDay.Pct != 13 || !u.SevenDay.ResetsAt.IsZero() {
		t.Fatalf("7d: %+v", u.SevenDay)
	}
	if u.Limited || u.FetchedAt.IsZero() {
		t.Fatalf("limited/fetchedAt: %+v", u)
	}
}

func TestUsageLimited(t *testing.T) {
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"five_hour":{"utilization":10},"seven_day":{"utilization":100}}`))
	}))
	defer s.Close()
	u, _ := c.Usage(context.Background(), "t")
	if !u.Limited {
		t.Fatal("want Limited")
	}
}

func TestRequestsCarryBetaHeaderAndUA(t *testing.T) {
	var hs []http.Header
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hs = append(hs, r.Header.Clone())
		switch r.URL.Path {
		case "/api/oauth/profile":
			w.Write([]byte(`{"account":{"uuid":"a","email":"e"},"organization":{"uuid":"o","name":"n"}}`))
		case "/v1/oauth/token":
			w.Write([]byte(`{"access_token":"x","expires_in":1}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer s.Close()
	ctx := context.Background()
	c.Usage(ctx, "tok")
	c.Profile(ctx, "tok")
	c.Refresh(ctx, Creds{RefreshToken: "r"})
	if len(hs) != 3 {
		t.Fatalf("want 3 requests, got %d", len(hs))
	}
	for i, h := range hs[:2] {
		if h.Get("Authorization") != "Bearer tok" || h.Get("anthropic-beta") != "oauth-2025-04-20" {
			t.Fatalf("req %d headers %v", i, h)
		}
	}
	for i, h := range hs {
		if h.Get("User-Agent") != "baton/9.9" {
			t.Fatalf("req %d UA %q", i, h.Get("User-Agent"))
		}
	}
}

func TestProfile(t *testing.T) {
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"account":{"uuid":"acc-1","email":"me@example.com"},"organization":{"uuid":"org-1","name":"Org One"}}`))
	}))
	defer s.Close()
	email, acc, org, name, err := c.Profile(context.Background(), "t")
	if err != nil || email != "me@example.com" || acc != "acc-1" || org != "org-1" || name != "Org One" {
		t.Fatalf("%q %q %q %q %v", email, acc, org, name, err)
	}
}

func TestNeedsRefresh(t *testing.T) {
	now := time.Unix(1000, 0)
	if !NeedsRefresh(Creds{ExpiresAt: now.Add(4 * time.Minute).UnixMilli()}, now) {
		t.Fatal("4m left should refresh")
	}
	if NeedsRefresh(Creds{ExpiresAt: now.Add(6 * time.Minute).UnixMilli()}, now) {
		t.Fatal("6m left should not refresh")
	}
}

// BATON_LIVE=1: read-only; prints only JSON key names of the live profile, never values.
func TestLiveProfileShape(t *testing.T) {
	if os.Getenv("BATON_LIVE") != "1" {
		t.Skip("BATON_LIVE not set")
	}
	blob, err := keychain.System().Get("Claude Code-credentials", os.Getenv("USER"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	json.Unmarshal(blob, &m)
	var cr struct{ AccessToken string }
	json.Unmarshal(m["claudeAiOauth"], &cr)
	req, _ := http.NewRequest("GET", "https://api.anthropic.com/api/oauth/profile", nil)
	req.Header.Set("Authorization", "Bearer "+cr.AccessToken)
	req.Header.Set("anthropic-beta", BetaHeader)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	t.Logf("status %d", resp.StatusCode)
	var v any
	json.NewDecoder(resp.Body).Decode(&v)
	var keys []string
	var walk func(p string, v any)
	walk = func(p string, v any) {
		if m, ok := v.(map[string]any); ok {
			for k, x := range m {
				keys = append(keys, p+k)
				walk(p+k+".", x)
			}
		}
	}
	walk("", v)
	sort.Strings(keys)
	t.Logf("keys: %v", keys)
}

func TestUsageRateLimited(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{{"", 0}, {"120", 2 * time.Minute}, {now.Add(5 * time.Minute).UTC().Format(http.TimeFormat), 5 * time.Minute}, {"soon", 0}} {
		c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.header != "" {
				w.Header().Set("Retry-After", tc.header)
			}
			w.WriteHeader(429)
		}))
		_, err := c.Usage(context.Background(), "t")
		s.Close()
		rl, ok := errors.AsType[RateLimitedError](err)
		if !ok || err.Error() != "GET /api/oauth/usage: HTTP 429" {
			t.Fatalf("%q: err = %v", tc.header, err)
		}
		if d := rl.RetryAfter - tc.want; d < -2*time.Second || d > 2*time.Second {
			t.Fatalf("%q: RetryAfter = %v, want %v", tc.header, rl.RetryAfter, tc.want)
		}
	}
}

func TestDefaultClientRefusesRedirects(t *testing.T) {
	stolen := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/stolen", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/stolen", func(w http.ResponseWriter, r *http.Request) { stolen++ })
	s := httptest.NewServer(mux)
	defer s.Close()
	c := New("9.9")
	c.TokenURL = s.URL + "/v1/oauth/token"
	if _, err := c.Refresh(context.Background(), Creds{RefreshToken: "r"}); err == nil {
		t.Fatal("refresh through a redirect succeeded")
	}
	if stolen != 0 {
		t.Fatal("followed the redirect with the refresh token")
	}
}

// A token reply without expires_in must not make the new token count as expired, or every poll would refresh
// (and rotate) it again.
func TestRefreshWithoutExpiresInLastsAnHour(t *testing.T) {
	c, _ := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"a2","refresh_token":"r2"}`))
	}))
	out, err := c.Refresh(context.Background(), Creds{RefreshToken: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(time.UnixMilli(out.ExpiresAt)); left < 50*time.Minute || NeedsRefresh(out, time.Now()) {
		t.Fatalf("expires in %v", left)
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	now := time.Now()
	for v, want := range map[string]time.Duration{"60": time.Minute, "3600": time.Hour, "86400": maxRetryAfter, "-5": 0, "x": 0,
		now.Add(10 * time.Hour).UTC().Format(http.TimeFormat): maxRetryAfter} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}

func usageOf(t *testing.T, body string) (state.Usage, error) {
	t.Helper()
	c, s := newClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
	defer s.Close()
	return c.Usage(context.Background(), "t")
}

// An answer without numbers is a failed reading, never 0%; a window the account doesn't have is fine.
func TestUsageWithoutNumbers(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"five_hour":null}`, `{"five_hour":{},"seven_day":{"utilization":null}}`} {
		if u, err := usageOf(t, body); !errors.Is(err, errNoNumbers) {
			t.Errorf("%s: %+v, %v", body, u, err)
		}
	}
	if u, err := usageOf(t, `{"five_hour":null,"seven_day":null,"limits":[]}`); err != nil || u.FiveHour != nil || u.FiveHourUnknown {
		t.Errorf("no limits at all: %+v, %v", u, err)
	}
	// one number missing doesn't hide the other
	if u, err := usageOf(t, `{"five_hour":{"utilization":100},"seven_day":{"utilization":null}}`); err != nil || !u.Limited || !u.SevenDayUnknown || u.FiveHourUnknown {
		t.Errorf("no 7d number: %+v, %v", u, err)
	}
	if u, err := usageOf(t, `{"five_hour":null,"seven_day":{"utilization":0}}`); err != nil || u.FiveHour != nil || u.SevenDay == nil {
		t.Errorf("no 5h window: %+v, %v", u, err)
	}
}

func TestUsageModelLimits(t *testing.T) {
	u, err := usageOf(t, `{"five_hour":{"utilization":41},"seven_day":null,"limits":[
		{"kind":"session","percent":41,"scope":null},
		{"kind":"weekly_scoped","percent":100,"resets_at":"2026-12-06T10:00:00Z","scope":{"model":{"display_name":"Fable"}}},
		{"kind":"weekly_scoped","percent":null,"scope":{"model":{"display_name":"X"}}}, 7, {"kind":"weekly_scoped","percent":"9","scope":[]}]}`)
	if err != nil || len(u.Models) != 1 || u.Models[0].Name != "Fable" || u.Models[0].Pct != 100 || u.Models[0].ResetsAt.IsZero() || u.Limited {
		t.Fatalf("%+v, %v", u, err)
	}
	if u, err := usageOf(t, `{"five_hour":{"utilization":4},"limits":{"changed":true}}`); err != nil || u.FiveHour.Pct != 4 {
		t.Fatalf("unknown limits: %+v, %v", u, err)
	}
}
