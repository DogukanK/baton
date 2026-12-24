package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Lines as Claude Code 2.1.353 writes them, cut down to what counts.
const (
	userLine  = `{"type":"user","isSidechain":false,"origin":{"kind":"human"},"message":{"role":"user","content":"do the task"},"timestamp":"2026-12-24T17:40:00.000Z"}`
	reply     = `{"type":"assistant","isSidechain":false,"message":{"model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"done"}]},"timestamp":"2026-12-24T17:41:00.000Z"}`
	fiveHour  = `{"type":"assistant","isSidechain":false,"error":"rate_limit","apiError":"usage_limit_reached","apiErrorStatus":429,"isApiErrorMessage":true,"quotaLimits":{"status":"rejected","resetsAt":1798135393,"rateLimitType":"five_hour","overageStatus":"rejected"},"message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 9:03pm (Europe/Istanbul)"}]},"timestamp":"2026-12-24T17:48:14.571Z"}`
	afterward = `{"type":"system","subtype":"informational","isMeta":false}
{"type":"last-prompt","lastPrompt":"do the task"}
{"type":"cost-state"}`
)

func chat(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStoppedAtLimit(t *testing.T) {
	kind := func(kind, name string) string {
		return strings.NewReplacer("five_hour", kind, "5-hour", name).Replace(fiveHour)
	}
	at := time.Date(2026, 12, 24, 17, 48, 14, 571e6, time.UTC)
	reset := time.Unix(1798135393, 0)
	for name, c := range map[string]struct {
		lines []string
		want  Limit
	}{
		"5-hour":                      {[]string{userLine, reply, userLine, fiveHour, afterward}, Limit{"five_hour", "", reset, at}},
		"weekly":                      {[]string{userLine, kind("seven_day", "weekly")}, Limit{"seven_day", "", reset, at}},
		"one model":                   {[]string{userLine, kind("seven_day_overage_included", "Fable")}, Limit{"seven_day_overage_included", "Fable", reset, at}},
		"a kind that is new to baton": {[]string{userLine, kind("seven_day_new", "Mythos")}, Limit{"seven_day_new", "Mythos", reset, at}},
		"out of credit":               {[]string{userLine, kind("overage", "monthly spend")}, Limit{"overage", "", reset, at}},
		"no reset given":              {[]string{userLine, strings.Replace(fiveHour, `"resetsAt":1798135393,`, "", 1)}, Limit{"five_hour", "", time.Time{}, at}},
		"notes and commands after it": {[]string{userLine, fiveHour,
			`{"type":"user","isMeta":true,"message":{"content":"a reminder"}}`,
			`{"type":"user","message":{"content":"<command-name>/usage</command-name>"}}`,
			`{"type":"user","message":{"content":[{"type":"text","text":"<local-command-stdout>50%</local-command-stdout>"}]}}`,
			`{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"a background job ended"}}`,
			`{"type":"user","isCompactSummary":true,"message":{"content":"summary"}}`,
			`{"type":"assistant","isSidechain":true,"message":{"model":"claude-opus-5-5","content":[{"type":"text","text":"a helper's answer"}]}}`,
			`{"type":"queue-operation","operation":"enqueue"}`}, Limit{"five_hour", "", reset, at}},
		"stopped again":  {[]string{fiveHour, userLine, kind("seven_day", "weekly")}, Limit{"seven_day", "", reset, at}},
		"cut-off line":   {[]string{userLine, fiveHour, `{"type":"assist`}, Limit{"five_hour", "", reset, at}},
		"odd field type": {[]string{userLine, strings.Replace(fiveHour, `"apiErrorStatus":429`, `"apiErrorStatus":"429","isMeta":"no","origin":"x"`, 1)}, Limit{"five_hour", "", reset, at}},
		"odd time":       {[]string{userLine, strings.Replace(fiveHour, "2026-12-24T17:48:14.571Z", "just now", 1)}, Limit{"five_hour", "", reset, time.Time{}}},
		"far from the end": {[]string{userLine, fiveHour,
			`{"type":"attachment","data":"` + strings.Repeat("x", 3<<20) + `"}`}, Limit{"five_hour", "", reset, at}},
	} {
		l, ok := StoppedAtLimit(chat(t, c.lines...))
		if !ok || l.Kind != c.want.Kind || l.Model != c.want.Model || !l.Resets.Equal(c.want.Resets) || !l.At.Equal(c.want.At) {
			t.Errorf("%s: %+v %v, want %+v", name, l, ok, c.want)
		}
	}

	busy := `{"type":"assistant","error":"rate_limit","apiError":null,"apiErrorStatus":429,"isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: Server is temporarily limiting requests (not your usage limit)"}]}}`
	for name, lines := range map[string][]string{
		"finished":                 {userLine, reply},
		"answered after the limit": {userLine, fiveHour, reply},
		"at work after the limit":  {userLine, fiveHour, `{"type":"user","origin":{"kind":"auto-continuation"},"message":{"content":"go on"}}`, `{"type":"assistant","message":{"model":"claude-opus-5-5","content":[{"type":"tool_use","name":"Bash"}]}}`, `{"type":"user","message":{"content":[{"type":"tool_result","content":"ok"}]}}`},
		"the person wrote":         {userLine, fiveHour, userLine},
		"stopped by the person":    {userLine, fiveHour, `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`},
		"server busy":              {userLine, busy},
		"server busy after it":     {userLine, fiveHour, busy},
		"another error":            {userLine, `{"type":"assistant","error":"server_error","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error"}]}}`},
		"only a warning":           {userLine, strings.NewReplacer("rejected", "allowed_warning", `"usage_limit_reached"`, "null").Replace(fiveHour)},
		"empty":                    {""},
	} {
		if l, ok := StoppedAtLimit(chat(t, lines...)); ok {
			t.Errorf("%s: %+v, want no limit", name, l)
		}
	}
	if _, ok := StoppedAtLimit(filepath.Join(t.TempDir(), "gone.jsonl")); ok {
		t.Error("a missing chat stopped at a limit")
	}
}

func TestLimitFromMessage(t *testing.T) {
	for msg, want := range map[string]Limit{
		"You've hit your 5-hour limit · resets 7pm (Europe/Istanbul)":                                               {Kind: "five_hour"},
		"You've hit your session limit · resets 7pm":                                                                {Kind: "five_hour"},
		"You've hit your weekly limit · resets Dec 26 at 11am (Europe/Istanbul)":                                    {Kind: "seven_day"},
		"You've hit your Fable limit · resets Dec 8 at 8pm (Europe/Istanbul). Switch to another model to continue.": {Model: "Fable"},
		"You've hit your monthly spend limit · /usage-credits to raise it":                                          {},
		"You've hit your limit.": {},
		"":                       {},
	} {
		if l, ok := LimitFromMessage(msg); !ok || l != want {
			t.Errorf("%q: %+v %v, want %+v", msg, l, ok, want)
		}
	}
	if l, ok := LimitFromMessage("API Error: Server is temporarily limiting requests (not your usage limit) · try again"); ok {
		t.Errorf("a busy server counts as a limit: %+v", l)
	}
}
