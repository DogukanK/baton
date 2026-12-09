// Package chats reads claude.ai conversations, GET only, so one can be carried into a new chat.
package chats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36"

type Conversation struct {
	UUID, Name string
	UpdatedAt  time.Time
}

type Client struct {
	HTTP    *http.Client
	Base    string
	Cookies map[string]string
}

// getOnly is the guard that keeps baton from ever writing to claude.ai, or sending its cookies anywhere else,
// redirects included.
type getOnly struct{ next http.RoundTripper }

func (g getOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return nil, fmt.Errorf("chats: %s refused, claude.ai access is read-only", r.Method)
	}
	if r.URL.Scheme != "https" || r.URL.Host != "claude.ai" {
		return nil, errors.New("chats: refused a request that isn't https://claude.ai")
	}
	return g.next.RoundTrip(r)
}

func NewClient(cookies map[string]string) *Client {
	return &Client{
		HTTP:    &http.Client{Timeout: 30 * time.Second, Transport: getOnly{http.DefaultTransport}},
		Base:    "https://claude.ai",
		Cookies: cookies,
	}
}

// retryWait is the pause before the second attempt; the third waits twice as long.
var retryWait = 2 * time.Second

// get retries 403, 429 and 5xx: claude.ai's edge refuses some requests from a script now and then,
// and the same request goes through a moment later.
func (c *Client) get(ctx context.Context, path string, out any) error {
	var status int
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * retryWait):
			}
		}
		var err error
		status, err = c.try(ctx, path, out)
		if err != nil || status == http.StatusOK {
			return err
		}
		if status != http.StatusForbidden && status != http.StatusTooManyRequests && status < 500 {
			break
		}
	}
	// no path: it holds account and chat ids, and this text reaches the log and a notification
	return fmt.Errorf("claude.ai refused the request (HTTP %d). Try again in a minute", status)
}

func (c *Client) try(ctx context.Context, path string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
	if err != nil {
		return 0, err
	}
	var jar []string
	for k, v := range c.Cookies {
		jar = append(jar, k+"="+v)
	}
	sort.Strings(jar)
	req.Header.Set("Cookie", strings.Join(jar, "; "))
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// *url.Error carries the full URL, with account and chat ids: keep only what went wrong
		if ue, ok := errors.AsType[*url.Error](err); ok {
			return 0, fmt.Errorf("claude.ai request failed: %w", ue.Err)
		}
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) // drain so the connection is reused
		return resp.StatusCode, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, err
	}
	return http.StatusOK, json.Unmarshal(b, out)
}

func (c *Client) chatOrg(ctx context.Context) (string, error) {
	var orgs []struct {
		UUID         string   `json:"uuid"`
		Capabilities []string `json:"capabilities"`
	}
	if err := c.get(ctx, "/api/organizations", &orgs); err != nil {
		return "", err
	}
	first := ""
	for _, o := range orgs {
		for _, cap := range o.Capabilities {
			if cap != "chat" {
				continue
			}
			if o.UUID == c.Cookies["lastActiveOrg"] {
				return o.UUID, nil
			}
			if first == "" {
				first = o.UUID
			}
		}
	}
	if first == "" {
		return "", errors.New("no chat organization on this account")
	}
	return first, nil
}

// Recent lists the n most recent conversations of the account's chat organization.
func (c *Client) Recent(ctx context.Context, n int) ([]Conversation, error) {
	org, err := c.chatOrg(ctx)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		UUID      string    `json:"uuid"`
		Name      string    `json:"name"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := c.get(ctx, fmt.Sprintf("/api/organizations/%s/chat_conversations?limit=%d", url.PathEscape(org), n), &raw); err != nil {
		return nil, err
	}
	out := make([]Conversation, len(raw))
	for i, r := range raw {
		out[i] = Conversation{r.UUID, r.Name, r.UpdatedAt}
	}
	return out, nil
}

// Get fetches one conversation as raw JSON.
func (c *Client) Get(ctx context.Context, uuid string) (map[string]any, error) {
	org, err := c.chatOrg(ctx)
	if err != nil {
		return nil, err
	}
	var conv map[string]any
	err = c.get(ctx, fmt.Sprintf("/api/organizations/%s/chat_conversations/%s?tree=True&rendering_mode=messages", url.PathEscape(org), url.PathEscape(uuid)), &conv)
	return conv, err
}
