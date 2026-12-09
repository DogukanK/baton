package chats

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRecentPicksChatOrg(t *testing.T) {
	var gotCookie, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/organizations":
			w.Write([]byte(`[{"uuid":"api-only","capabilities":["api"]},{"uuid":"chat1","capabilities":["chat"]},{"uuid":"chat2","capabilities":["chat","x"]}]`))
		case "/api/organizations/chat2/chat_conversations":
			gotCookie, gotUA = r.Header.Get("Cookie"), r.Header.Get("User-Agent")
			if r.URL.Query().Get("limit") != "5" {
				t.Errorf("limit = %q", r.URL.Query().Get("limit"))
			}
			w.Write([]byte(`[{"uuid":"c1","name":"First","updated_at":"2026-01-02T03:04:05Z"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL, Cookies: map[string]string{"lastActiveOrg": "chat2"}}
	got, err := c.Recent(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UUID != "c1" || got[0].Name != "First" || got[0].UpdatedAt.Year() != 2026 {
		t.Fatalf("got %+v", got)
	}
	if !strings.Contains(gotCookie, "lastActiveOrg=chat2") || !strings.Contains(gotUA, "Mozilla") {
		t.Fatalf("headers cookie=%q ua=%q", gotCookie, gotUA)
	}
}

func conv(msgs ...map[string]any) map[string]any {
	l := make([]any, len(msgs))
	for i, m := range msgs {
		l[i] = m
	}
	return map[string]any{"chat_messages": l}
}

func msg(sender string, texts ...string) map[string]any {
	var blocks []any
	for _, t := range texts {
		blocks = append(blocks, map[string]any{"type": "text", "text": t})
	}
	return map[string]any{"sender": sender, "content": blocks}
}

func TestRenderOrderAndHeaders(t *testing.T) {
	m := msg("human", "hello")
	m["attachments"] = []any{map[string]any{"file_name": "a.txt", "extracted_content": "body"}}
	out := Render(conv(m, msg("assistant", "hi there")), "My chat", 10000)
	want := "This continues the conversation \"My chat\" from another account. Read it, tell me in one or two sentences where we left off, then carry on from there.\n\n---\n\n"
	if !strings.HasPrefix(out, want) {
		t.Fatalf("heading wrong:\n%s", out)
	}
	i, j := strings.Index(out, "### Me\nhello"), strings.Index(out, "### Claude\nhi there")
	if i < 0 || j < i {
		t.Fatalf("order wrong:\n%s", out)
	}
	if !strings.Contains(out, "[attachment: a.txt]\nbody") {
		t.Fatalf("attachment missing:\n%s", out)
	}
}

func TestRenderSkipsToolOnlyTurns(t *testing.T) {
	tool := map[string]any{"sender": "assistant", "content": []any{map[string]any{"type": "tool_use"}}}
	out := Render(conv(msg("human", "q"), tool, msg("assistant", "a")), "t", 10000)
	if strings.Count(out, "### Claude") != 1 {
		t.Fatalf("tool turn not skipped:\n%s", out)
	}
}

func TestRenderBudgetKeepsFirstAndNewest(t *testing.T) {
	var ms []map[string]any
	for _, s := range []string{"FIRST", "mid1", "mid2", "mid3", "NEWEST"} {
		ms = append(ms, msg("human", s+strings.Repeat("x", 100)))
	}
	full := Render(conv(ms...), "t", 1<<20)
	out := Render(conv(ms...), "t", len(full)-250)
	if !strings.Contains(out, "FIRST") || !strings.Contains(out, "NEWEST") {
		t.Fatalf("first/newest lost:\n%s", out)
	}
	if strings.Contains(out, "mid1") || !strings.Contains(out, "_[") || !strings.Contains(out, " earlier messages left out to fit]_") {
		t.Fatalf("middle handling wrong:\n%s", out)
	}
	if strings.Index(out, "FIRST") > strings.Index(out, "left out") || strings.Index(out, "left out") > strings.Index(out, "NEWEST") {
		t.Fatalf("marker not between:\n%s", out)
	}
}

func TestClientRefusesNonGET(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	c := NewClient(map[string]string{})
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		req, _ := http.NewRequest(m, srv.URL, strings.NewReader("x"))
		if _, err := c.HTTP.Do(req); err == nil {
			t.Fatalf("%s was allowed", m)
		}
	}
	// a GET anywhere but https://claude.ai would carry the session cookie off the site
	for _, u := range []string{srv.URL, "http://claude.ai/api", "https://claude.ai.evil.example/api"} {
		req, _ := http.NewRequest("GET", u, nil)
		if _, err := c.HTTP.Do(req); err == nil {
			t.Fatalf("GET %s was allowed", u)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("request reached the network")
	}
}

func TestRenderFollowsCurrentBranch(t *testing.T) {
	mk := func(id, parent, sender, text string) map[string]any {
		m := msg(sender, text)
		m["uuid"], m["parent_message_uuid"] = id, parent
		return m
	}
	c := conv(
		mk("m1", rootParent, "human", "question"),
		mk("m2", "m1", "assistant", "first answer"),
		mk("m3", "m2", "human", "ABANDONED edit"),
		mk("m4", "m2", "human", "edited follow-up"),
		mk("m5", "m4", "assistant", "final answer"),
	)
	c["current_leaf_message_uuid"] = "m5"
	out := Render(c, "t", 10000)
	if strings.Contains(out, "ABANDONED") {
		t.Fatalf("abandoned branch rendered:\n%s", out)
	}
	last := -1
	for _, s := range []string{"question", "first answer", "edited follow-up", "final answer"} {
		i := strings.Index(out, s)
		if i <= last {
			t.Fatalf("%q missing or out of order:\n%s", s, out)
		}
		last = i
	}
	c["current_leaf_message_uuid"] = "gone" // broken chain falls back to flat order
	if !strings.Contains(Render(c, "t", 10000), "ABANDONED") {
		t.Fatal("no flat fallback")
	}
}

func TestRenderHugeTurnStaysWithinBudget(t *testing.T) {
	huge := strings.Repeat("é", 5000)
	for _, c := range []map[string]any{
		conv(msg("human", huge)),
		conv(msg("human", huge), msg("assistant", "ok"), msg("human", huge)),
	} {
		out := Render(c, "t", 1000)
		if n := len([]rune(out)); n > 1000 {
			t.Fatalf("%d runes > budget", n)
		}
		if !strings.Contains(out, "_[truncated to fit]_") {
			t.Fatalf("no truncation marker:\n%s", out)
		}
	}
}

func TestGetRetriesTransientRefusal(t *testing.T) {
	retryWait = 0
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write([]byte(`[{"uuid":"o1","capabilities":["chat"]}]`))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL}
	if org, err := c.chatOrg(context.Background()); err != nil || org != "o1" {
		t.Fatalf("org=%q err=%v hits=%d", org, err, hits.Load())
	}
}

func TestGetGivesUpWithoutLeakingPath(t *testing.T) {
	retryWait = 0
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL, Cookies: map[string]string{"lastActiveOrg": "secret-org"}}
	_, err := c.Get(context.Background(), "secret-chat")
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "/api") {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3 attempts", hits.Load())
	}
}

func TestGetDoesNotRetryNotFound(t *testing.T) {
	retryWait = 0
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL}
	if _, err := c.chatOrg(context.Background()); err == nil || hits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

// A network failure must not put the request URL (account and chat ids) into the error, which reaches the log
// and a notification.
func TestNetworkErrorsLeaveOutTheURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	base := srv.URL
	srv.Close() // connection refused from here on
	c := &Client{HTTP: &http.Client{}, Base: base}
	_, err := c.try(context.Background(), "/api/organizations/org-secret-id/chat_conversations/chat-secret-id", nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret-id") || strings.Contains(err.Error(), base) {
		t.Fatalf("error leaks the URL: %v", err)
	}
}
