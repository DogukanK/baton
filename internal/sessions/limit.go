package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Limit is the usage limit a turn stopped on.
type Limit struct {
	Kind   string    // Claude's name for it: FiveHour, SevenDay, or one for a single model or for paid extra use; "" when not known
	Model  string    // the one model it is for, named as in the usage numbers ("Fable"); "" for a limit of the whole account
	Resets time.Time // zero when not known
	At     time.Time // when the turn stopped; zero when not known
}

// Kinds of limit that are about the whole account.
const (
	FiveHour = "five_hour"
	SevenDay = "seven_day"
)

var limitName = regexp.MustCompile(`hit your (.+?) limit`)

// LimitFromMessage tells the limit from the message Claude Code shows for it, as far as that names it. ok is false when
// the message says the server was busy: that has the same error code, with no limit behind it.
func LimitFromMessage(msg string) (l Limit, ok bool) {
	if strings.Contains(msg, "not your usage limit") {
		return Limit{}, false
	}
	if m := limitName.FindStringSubmatch(msg); m != nil {
		switch {
		case m[1] == "5-hour", m[1] == "session":
			l.Kind = FiveHour
		case m[1] == "weekly":
			l.Kind = SevenDay
		case unicode.IsUpper(rune(m[1][0])): // "monthly spend" and the like are no model
			l.Model = m[1]
		}
	}
	return l, true
}

// The end of a chat is nearly always in its last few lines. After a very long one there can be large attachments.
const tailFirst, tailMax = 256 << 10, 16 << 20

// StoppedAtLimit reports the usage limit the chat Claude Code records at path (<session id>.jsonl) stopped on. ok is
// false when it ended in any other way, or when anybody has written, or Claude has answered, since.
func StoppedAtLimit(path string) (l Limit, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return Limit{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Limit{}, false
	}
	for size := int64(tailFirst); ; size *= 4 {
		from := max(0, st.Size()-size)
		b := make([]byte, st.Size()-from)
		if _, err := f.ReadAt(b, from); err != nil && !errors.Is(err, io.EOF) {
			return Limit{}, false
		}
		lines := bytes.Split(b, []byte("\n"))
		if from > 0 {
			lines = lines[1:] // cut off in front
		}
		for _, line := range slices.Backward(lines) {
			if l, decided := lastTurn(line); decided {
				if l == nil {
					return Limit{}, false
				}
				return *l, true
			}
		}
		if from == 0 || size >= tailMax {
			return Limit{}, false
		}
	}
}

// lastTurn is what one line says about how the chat ended: on limit l, or with nil in another way. decided is false for
// a line that isn't part of the conversation.
func lastTurn(line []byte) (l *Limit, decided bool) {
	var v struct {
		Type       string `json:"type"`
		Timestamp  string `json:"timestamp"`
		Sidechain  bool   `json:"isSidechain"`
		Meta       bool   `json:"isMeta"`
		Synthetic  bool   `json:"isSynthetic"`
		Summary    bool   `json:"isCompactSummary"`
		OnlyShown  bool   `json:"isVisibleInTranscriptOnly"`
		IsAPIError bool   `json:"isApiErrorMessage"`
		APIError   string `json:"apiError"`
		Quota      struct {
			Status   string `json:"status"`
			Type     string `json:"rateLimitType"`
			ResetsAt int64  `json:"resetsAt"`
		} `json:"quotaLimits"`
		Origin struct {
			Kind string `json:"kind"`
		} `json:"origin"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	// none of this is documented: a field with another type than expected counts as absent
	var odd *json.UnmarshalTypeError
	if err := json.Unmarshal(line, &v); err != nil && !errors.As(err, &odd) || v.Sidechain {
		return nil, false
	}
	text, toolResult := messageText(v.Message.Content)
	switch v.Type {
	case "assistant":
		if !v.IsAPIError || v.APIError != "usage_limit_reached" && v.Quota.Status != "rejected" {
			return nil, true
		}
		l, _ := LimitFromMessage(text)
		if v.Quota.Type != "" {
			l.Kind = v.Quota.Type
		}
		if l.Kind == FiveHour || l.Kind == SevenDay {
			l.Model = ""
		}
		if v.Quota.ResetsAt > 0 {
			l.Resets = time.Unix(v.Quota.ResetsAt, 0)
		}
		l.At, _ = time.Parse(time.RFC3339, v.Timestamp)
		return &l, true
	case "user":
		aside := v.Meta || v.Synthetic || v.Summary || v.OnlyShown || toolResult || slices.Contains(notThePerson, v.Origin.Kind) ||
			slices.ContainsFunc(localCommand, func(tag string) bool { return strings.HasPrefix(text, tag) })
		return nil, !aside
	}
	return nil, false
}

// notThePerson are the origins of messages that didn't come from the person, and localCommand how lines about commands
// begin that Claude Code answered itself. Claude Desktop reads the end of a chat the same way.
var (
	notThePerson = []string{"task-notification", "peer", "channel", "coordinator", "observer", "observer-activity", "auto-continuation"}
	localCommand = []string{"<command-name>", "<command-message>", "<command-args>", "<bash-input>", "<local-command-stdout>", "<local-command-stderr>", "<bash-stdout>", "<bash-stderr>"}
)

// messageText is the first text in a message's content, which is a string or a list of blocks.
func messageText(content json.RawMessage) (text string, toolResult bool) {
	if json.Unmarshal(content, &text) == nil {
		return text, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks) // odd content has no text
	for _, b := range blocks {
		toolResult = toolResult || b.Type == "tool_result"
		if text == "" && b.Type == "text" {
			text = b.Text
		}
	}
	return text, toolResult
}
