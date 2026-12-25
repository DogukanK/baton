// Package l10n has what baton shows in the menu, the Settings window and notifications in the user's language. The rest of
// baton makes these texts in English, for the command line and the log too; internal/ui passes them through Text last.
package l10n

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

var turkish atomic.Bool

// SetTurkish makes Text translate to Turkish, or leave its text in English.
func SetTurkish(on bool) { turkish.Store(on) }

// Text is s, an English text of baton's, in the language that is set. What has no translation stays as it is.
func Text(s string) string {
	if !turkish.Load() {
		return s
	}
	s, _ = Turkish(s)
	return s
}

// pattern is a text with something of its own in it, like "Added {a}.": a word in braces stands for any text. With a "!"
// at its end that text is translated too, else it is a name or a number. {n}, {p} and {v} are one word: a number, a
// percentage, a version. {t} is a time of day, with or without its date. {notes} is a text of somebody else, up to the end.
type pattern struct {
	in    *regexp.Regexp
	names []string
	out   string
	fixed int // how much of it isn't in braces
	// what it starts and ends with, to pass over most patterns without trying them
	head, tail string
}

var hole = regexp.MustCompile(`\{([a-z]+)(!?)\}`)

// texts are the entries of tr without and with braces. The pattern that says the most comes first.
var texts = sync.OnceValues(func() (map[string]string, []pattern) {
	plain, open := map[string]string{}, []pattern{}
	for _, t := range tr {
		holes := hole.FindAllStringSubmatch(t[0], -1)
		if holes == nil {
			plain[t[0]] = t[1]
			continue
		}
		p, at := pattern{out: t[1], fixed: len(hole.ReplaceAllString(t[0], ""))}, 0
		in := "^" // in one line: the others are translated on their own
		for i, h := range hole.FindAllStringIndex(t[0], -1) {
			any := "(.+?)"
			switch holes[i][1] {
			case "n", "p", "v":
				any = `(\S+?)`
			case "t":
				any = `((?:[A-Z][a-z][a-z] \d\d? )?\d\d:\d\d)`
			}
			in += regexp.QuoteMeta(t[0][at:h[0]]) + any
			at = h[1]
			p.names = append(p.names, holes[i][1]+holes[i][2])
		}
		p.in = regexp.MustCompile(in + regexp.QuoteMeta(t[0][at:]) + "$")
		p.head, p.tail = t[0][:strings.Index(t[0], "{")], t[0][at:]
		open = append(open, p)
	}
	slices.SortStableFunc(open, func(a, b pattern) int { return cmp.Compare(b.fixed, a.fixed) })
	return plain, open
})

const maxSentences = 12

// sentences translates s if it is several sentences and each has an entry. It goes before whole: there a name may be any
// text, so also the sentences after it. More than maxSentences would take too long; baton's own texts have a few.
func sentences(s string) (string, bool) {
	n := 0
	for i := range s {
		if ends(s, i) {
			n++
		}
	}
	if n > maxSentences {
		return "", false
	}
	failed := map[int]bool{} // from where on it isn't sentences
	var from func(at int) (string, bool)
	from = func(at int) (string, bool) {
		if failed[at] {
			return "", false
		}
		for i := at + 1; i < len(s); i++ {
			if !ends(s, i) {
				continue
			}
			first, ok := whole(s[at:i])
			if !ok {
				continue
			}
			rest, ok := from(i + 1)
			if !ok {
				rest, ok = whole(s[i+1:])
			}
			if ok {
				return first + " " + rest, true
			}
		}
		failed[at] = true
		return "", false
	}
	return from(0)
}

// withNotes translates s if it ends with a text of somebody else, {notes}, which stays as it is.
func withNotes(s string) (string, bool) {
	_, open := texts()
	for _, p := range open {
		if slices.Contains(p.names, "notes") && p.in.MatchString(s) {
			return whole(s)
		}
	}
	return "", false
}

// ends reports whether s[i] is the space after a sentence.
func ends(s string, i int) bool { return i > 0 && s[i] == ' ' && strings.IndexByte(".?!", s[i-1]) >= 0 }

// Turkish is s in Turkish. ok is false when a part of it has no translation and stays in English.
func Turkish(s string) (out string, ok bool) {
	if plain, _ := texts(); plain[s] != "" {
		return plain[s], true
	}
	if out, ok := withNotes(s); ok {
		return out, true
	}
	if out, ok := sentences(s); ok {
		return out, true
	}
	partly, ok := whole(s)
	if ok {
		return partly, true
	}
	for _, sep := range []string{"\n", "  ", " · "} {
		if parts := strings.Split(s, sep); len(parts) > 1 {
			ok = true
			for i, p := range parts {
				t, found := Turkish(p)
				parts[i], ok = t, ok && found
			}
			return strings.Join(parts, sep), ok
		}
	}
	for i := range s { // sentence by sentence
		if ends(s, i) {
			if first, ok := whole(s[:i]); ok {
				rest, ok := Turkish(s[i+1:])
				return first + " " + rest, ok
			}
		}
	}
	if partly != "" {
		return partly, false
	}
	return s, named.MatchString(s) || !strings.Contains(strings.TrimSpace(s), " ") // a single word is a name, an email or a time
}

// named is how a row of the menu and the menu bar's tooltip begin: with an account's name.
var named = regexp.MustCompile("^([✓\u2003]|baton:) ")

// standIns are what baton shows in the place of a name.
var standIns = map[string]bool{"a removed account": true, "Untitled chat": true}

// whole translates s if it is one entry, or a number with its unit. If only the error in it, {e!}, has no translation, it
// returns the rest in Turkish and false.
func whole(s string) (string, bool) {
	plain, open := texts()
	partly := ""
	if out, ok := plain[s]; ok {
		return out, true
	}
	for _, p := range open {
		if !strings.HasPrefix(s, p.head) || !strings.HasSuffix(s, p.tail) {
			continue
		}
		m := p.in.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		var fill []string
		all := true
		for i, name := range p.names {
			v := m[i+1]
			if strings.HasSuffix(name, "!") {
				var ok bool
				v, ok = Turkish(v)
				all = all && ok
			} else if standIns[v] {
				v = plain[v]
			}
			fill = append(fill, "{"+strings.TrimSuffix(name, "!")+"}", v)
		}
		if all {
			return strings.NewReplacer(fill...).Replace(p.out), true
		}
		if partly == "" && slices.Contains(p.names, "e!") {
			partly = strings.NewReplacer(fill...).Replace(p.out)
		}
	}
	if out, ok := measure(s); ok {
		return out, true
	}
	return partly, false
}

var (
	used  = regexp.MustCompile(`^(?:([^·]*) )?(\d+(?:\.\d+)?)%(?: \((resets )?([^·()]+)\))?( ↑)?$`)
	words = regexp.MustCompile(`(?i)^\d+(\.\d+)? (second|minute|hour|day|point)s?( \d+ (second|minute|hour|day)s?)*$`)
	word  = regexp.MustCompile(`(?i)(second|minute|hour|day|point)s?`)
	short = regexp.MustCompile(`^\d+[dhms]( \d+[dhms])*$`)
	left  = regexp.MustCompile(`^([^·]+) in (\d+[dhm](?: \d+[hm])?)$`)
	oneOf = regexp.MustCompile(`^[a-z]+(, [a-z]+)* or [a-z]+$`)
	date  = regexp.MustCompile(`^([A-Z][a-z][a-z]) (\d\d?)( \d\d:\d\d)?$`)

	unit   = map[string]string{"second": "saniye", "minute": "dakika", "hour": "saat", "day": "gün", "point": "puan", "s": "sn", "m": "dk", "h": "sa", "d": "gün"}
	months = map[string]string{"Jan": "Oca", "Feb": "Şub", "Mar": "Mar", "Apr": "Nis", "May": "May", "Jun": "Haz", "Jul": "Tem", "Aug": "Ağu", "Sep": "Eyl", "Oct": "Eki", "Nov": "Kas", "Dec": "Ara"}
)

// measure translates numbers: "5h 92% (resets 14:30)" with or without what is before and after the percentage, "2 hours
// 30 minutes", "2h 30m", "5h in 2h 30m" and "Jan 2 15:04". So it does "auto, ask or off", the values of a setting.
func measure(s string) (string, bool) {
	if m := used.FindStringSubmatch(s); m != nil {
		out := "%" + m[2]
		if m[1] != "" {
			before := strings.Split(m[1], " ")
			if last := len(before) - 1; short.MatchString(before[last]) { // not the account's name
				before[last], _ = measure(before[last])
			}
			out = strings.Join(before, " ") + " " + out
		}
		if m[4] != "" {
			at, _ := Turkish(m[4])
			if m[3] != "" {
				at = "yenilenme " + at
			}
			out += " (" + at + ")"
		}
		return out + m[5], true
	}
	if words.MatchString(s) {
		return word.ReplaceAllStringFunc(s, func(w string) string { return unit[strings.TrimSuffix(strings.ToLower(w), "s")] }), true
	}
	if short.MatchString(s) {
		parts := strings.Split(s, " ")
		for i, p := range parts {
			parts[i] = p[:len(p)-1] + " " + unit[p[len(p)-1:]]
		}
		return strings.Join(parts, " "), true
	}
	if m := left.FindStringSubmatch(s); m != nil {
		which, _ := Turkish(m[1])
		in, _ := measure(m[2])
		return which + " limiti " + in + " sonra", true
	}
	if oneOf.MatchString(s) {
		return strings.Replace(s, " or ", " ya da ", 1), true
	}
	if m := date.FindStringSubmatch(s); m != nil && months[m[1]] != "" {
		return fmt.Sprintf("%s %s%s", m[2], months[m[1]], m[3]), true
	}
	return "", false
}
