package sessions

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/state"
)

// RemovedTag ends the name of a backup folder with the records Share removed: "<time>-chats".
const RemovedTag = "-chats"

// Merge says what Share did.
type Merge struct {
	Written int // records copied to an account that lacked them, or had an older version
	Removed int // chats deleted everywhere, because they were deleted on one account
	PutBack int // chats that vanished from one account in bulk, and so were not deleted on the others
}

const archiveStamp = "archiveSetAtMs"

// stamped are the changes the user can make to a chat without a new message. lastActivityAt doesn't move, so Desktop
// stamps each with its own time; the later one counts, on whichever account it was made.
var stamped = []struct {
	stamp  string
	fields []string
}{
	{archiveStamp, []string{"isArchived", archiveStamp}},
	{"titleSetAtMs", []string{"title", "titleSource", "titleSetAtMs", "previousTitles"}},
}

// record is one local_*.json. rec is nil when it can't be parsed.
type record struct {
	path string
	data []byte
	mode os.FileMode
	rec  map[string]json.RawMessage
}

func (r record) num(field string) (f float64) {
	_ = json.Unmarshal(r.rec[field], &f) // absent or not a number: 0, older than any
	return f
}

// Share merges Desktop's Code tab index (local_*.json) across the accounts' folders.
// Newest lastActivityAt wins, except for what the user changes without a message (stamped). A name recorded at the last
// merge that is now missing from a folder that listed it then was deleted by the user and is removed everywhere, with
// a copy left in batonHome's backups. When most of a long list is missing without Desktop's marks for deleted chats, no
// user did that: it is put back.
// Folders with no index entry never cause deletions.
// Call only while Desktop is quit (the caller enforces this).
func Share(desktopDir, batonHome string, accounts []state.AccountKey) (m Merge, err error) {
	tombPath := filepath.Join(batonHome, "sessions-index.json")
	var tomb map[string][]string // "<accountUuid>/<orgUuid>" -> names that folder had at the last merge
	if b, rerr := os.ReadFile(tombPath); rerr == nil {
		if json.Unmarshal(b, &tomb) != nil {
			tomb = nil // corrupt or old flat format: no deletions, rewritten below
		}
	}

	dirs := make([]string, len(accounts))
	files := make([]map[string]record, len(accounts))
	for i, k := range accounts {
		dirs[i] = filepath.Join(desktopDir, "claude-code-sessions", k.AccountUUID, k.OrgUUID)
		if err := os.MkdirAll(dirs[i], 0o700); err != nil {
			return m, err
		}
		if files[i], err = readRecords(dirs[i]); err != nil {
			return m, err
		}
	}

	deleted := map[string]bool{}
	for i, k := range accounts {
		had := tomb[k.AccountUUID+"/"+k.OrgUUID]
		var gone []string
		for _, n := range had {
			if _, ok := files[i][n]; ok {
				continue
			}
			if _, err := os.Lstat(filepath.Join(dirs[i], deletedMark(n))); err == nil {
				deleted[n] = true
			} else {
				gone = append(gone, n)
			}
		}
		if len(gone) > 10 && len(gone)*3 > len(had) {
			m.PutBack += len(gone)
			continue
		}
		for _, n := range gone {
			deleted[n] = true
		}
	}
	aside := filepath.Join(batonHome, "backups", time.Now().UTC().Format(time.RFC3339)+RemovedTag)
	for n := range deleted {
		if !slices.ContainsFunc(files, func(in map[string]record) bool { _, ok := in[n]; return ok }) {
			continue // gone everywhere already
		}
		m.Removed++
		for i, k := range accounts {
			f, ok := files[i][n]
			if !ok || f.data == nil { // unreadable: without a copy it may not go
				continue
			}
			copyDir := filepath.Join(aside, k.AccountUUID, k.OrgUUID)
			if err := os.MkdirAll(copyDir, 0o700); err != nil {
				return m, err
			}
			if err := fsx.WriteFileAtomic(filepath.Join(copyDir, n), f.data, 0o600); err != nil {
				return m, err
			}
			if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return m, err
			}
			delete(files[i], n)
		}
	}

	names := map[string]bool{}
	for i := range files {
		for n, f := range files[i] {
			if f.rec != nil {
				names[n] = true
			}
		}
	}
	for n := range names {
		var all []record
		for i := range files {
			if f, ok := files[i][n]; ok && f.rec != nil {
				all = append(all, f)
			}
		}
		newest := latest(all, "lastActivityAt")
		for i := range dirs {
			cur, ok := files[i][n]
			if ok && cur.rec == nil { // keep unparseable files untouched
				continue
			}
			want := cur
			if !ok || cur.num("lastActivityAt") < newest.num("lastActivityAt") {
				want = newest
			}
			if want.data, err = withStamped(want, all); err != nil {
				return m, err
			}
			if ok && bytes.Equal(want.data, cur.data) {
				continue
			}
			if err := fsx.WriteFileAtomic(filepath.Join(dirs[i], n), want.data, want.mode); err != nil {
				return m, err
			}
			m.Written++
		}
	}

	idx := map[string][]string{}
	for _, k := range accounts {
		idx[k.AccountUUID+"/"+k.OrgUUID] = slices.Sorted(maps.Keys(names))
	}
	out, _ := json.Marshal(idx) // cannot fail: map of string slices
	if err := os.MkdirAll(batonHome, 0o700); err != nil {
		return m, err
	}
	return m, fsx.WriteFileAtomic(tombPath, out, 0o600)
}

// deletedMark is the file Desktop leaves in the folder when the user deletes the chat whose record is name.
func deletedMark(name string) string {
	return "deleted_" + strings.TrimSuffix(strings.TrimPrefix(name, "local_"), ".json")
}

// readRecords reads the local_*.json files in dir, by name.
func readRecords(dir string) (map[string]record, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]record{}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, "local_") || !strings.HasSuffix(n, ".json") {
			continue
		}
		f := record{path: filepath.Join(dir, n), mode: 0o600}
		if f.data, err = os.ReadFile(f.path); err == nil {
			if json.Unmarshal(f.data, &f.rec) != nil {
				f.rec = nil
			}
			if st, err := os.Stat(f.path); err == nil {
				f.mode = st.Mode().Perm()
			}
		}
		out[n] = f
	}
	return out, nil
}

// latest is the record with the highest number in field; the first of equals. There is at least one.
func latest(rs []record, field string) record {
	return slices.MaxFunc(rs, func(a, b record) int { return cmp.Compare(a.num(field), b.num(field)) })
}

// withStamped is r's content with the later stamped changes of the chat's other versions. An archive made before the
// chat was last used doesn't count any more.
func withStamped(r record, all []record) ([]byte, error) {
	rec := maps.Clone(r.rec)
	for _, c := range stamped {
		from := latest(all, c.stamp)
		at := from.num(c.stamp)
		if at <= r.num(c.stamp) {
			continue
		}
		if c.stamp == archiveStamp && string(from.rec["isArchived"]) == "true" && at < r.num("lastActivityAt") {
			continue
		}
		for _, f := range c.fields {
			if v, ok := from.rec[f]; ok {
				rec[f] = v
			} else {
				delete(rec, f)
			}
		}
	}
	if maps.EqualFunc(rec, r.rec, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
		return r.data, nil // byte for byte what Desktop wrote
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(rec)
	return bytes.TrimSpace(buf.Bytes()), err
}
