package chats

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const truncMark = "\n\n_[truncated to fit]_"

// rootParent is the placeholder parent claude.ai gives the first message of a conversation.
const rootParent = "00000000-0000-4000-8000-000000000000"

// Render turns the current branch of a conversation into paste-ready text of at most budget runes.
// Over budget it keeps the first turn and the newest ones that fit; a single turn too big is truncated.
func Render(conv map[string]any, title string, budget int) string {
	head := fmt.Sprintf("This continues the conversation \"%s\" from another account. Read it, tell me in one or two sentences where we left off, then carry on from there.\n\n---\n\n", title)
	var turns []string
	for _, mm := range currentBranch(conv) {
		if t := renderTurn(mm); t != "" {
			turns = append(turns, t)
		}
	}
	join := func(ts ...string) string { return strings.Join(ts, "\n\n") }
	avail := budget - utf8.RuneCountInString(head)
	if avail < 0 {
		avail = 0
	}
	all := join(turns...)
	if utf8.RuneCountInString(all) <= avail {
		return head + all
	}
	if len(turns) <= 1 {
		return head + trunc(all, avail)
	}
	markerMax := utf8.RuneCountInString(fmt.Sprintf("_[%d earlier messages left out to fit]_", len(turns)))
	first := trunc(turns[0], avail/2)
	room := avail - utf8.RuneCountInString(first) - markerMax - 4
	var tail []string // newest first
	for i := len(turns) - 1; i >= 1; i-- {
		n := utf8.RuneCountInString(turns[i])
		if n+2 <= room {
			tail = append(tail, turns[i])
			room -= n + 2
			continue
		}
		if len(tail) == 0 && room > 2 {
			tail = append(tail, trunc(turns[i], room-2))
		}
		break
	}
	for i, j := 0, len(tail)-1; i < j; i, j = i+1, j-1 {
		tail[i], tail[j] = tail[j], tail[i]
	}
	parts := []string{first}
	if omitted := len(turns) - 1 - len(tail); omitted > 0 {
		s := "s"
		if omitted == 1 {
			s = ""
		}
		parts = append(parts, fmt.Sprintf("_[%d earlier message%s left out to fit]_", omitted, s))
	}
	return head + join(append(parts, tail...)...)
}

// trunc cuts s to at most n runes, ending with a marker when it had to cut.
func trunc(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	m := utf8.RuneCountInString(truncMark)
	if n <= m {
		return string([]rune(truncMark)[:max(n, 0)])
	}
	return string([]rune(s)[:n-m]) + truncMark
}

// currentBranch follows parent links back from current_leaf_message_uuid; on a missing leaf or broken chain it returns the flat order.
func currentBranch(conv map[string]any) []any {
	msgs, _ := conv["chat_messages"].([]any)
	leaf, _ := conv["current_leaf_message_uuid"].(string)
	if leaf == "" {
		return msgs
	}
	byID := map[string]map[string]any{}
	for _, mm := range msgs {
		m, _ := mm.(map[string]any)
		if id, _ := m["uuid"].(string); id != "" {
			byID[id] = m
		}
	}
	var rev []any
	for id := leaf; id != "" && id != rootParent; {
		m, ok := byID[id]
		if !ok || len(rev) > len(msgs) {
			return msgs
		}
		rev = append(rev, m)
		id, _ = m["parent_message_uuid"].(string)
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

func renderTurn(mm any) string {
	m, _ := mm.(map[string]any)
	var parts []string
	blocks, _ := m["content"].([]any)
	for _, b := range blocks {
		if bm, _ := b.(map[string]any); bm["type"] == "text" {
			if s, _ := bm["text"].(string); s != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) == 0 {
		if s, _ := m["text"].(string); s != "" {
			parts = append(parts, s)
		}
	}
	atts, _ := m["attachments"].([]any)
	for _, a := range atts {
		am, _ := a.(map[string]any)
		name, _ := am["file_name"].(string)
		body, _ := am["extracted_content"].(string)
		if name == "" && body == "" {
			continue
		}
		parts = append(parts, "[attachment: "+name+"]\n"+body)
	}
	if len(parts) == 0 {
		return ""
	}
	who := "Claude"
	if m["sender"] == "human" {
		who = "Me"
	}
	return "### " + who + "\n" + strings.Join(parts, "\n\n")
}
