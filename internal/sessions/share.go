package sessions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/state"
)

// Share merges Desktop's Code tab index (local_*.json) across the accounts' folders.
// Newest lastActivityAt wins. A name recorded at the last merge that is now missing from
// a folder that listed it then was deleted by the user and is removed everywhere.
// Folders with no index entry never cause deletions.
// Call only while Desktop is quit (the caller enforces this).
func Share(desktopDir, batonHome string, accounts []state.AccountKey) (merged int, err error) {
	tombPath := filepath.Join(batonHome, "sessions-index.json")
	var tomb map[string][]string // "<accountUuid>/<orgUuid>" -> names that folder had at the last merge
	if b, rerr := os.ReadFile(tombPath); rerr == nil {
		if json.Unmarshal(b, &tomb) != nil {
			tomb = nil // corrupt or old flat format: no deletions, rewritten below
		}
	}

	type file struct {
		path string
		data []byte
		mode os.FileMode
		ts   float64
		ok   bool // parseable
	}
	dirs := make([]string, len(accounts))
	files := make([]map[string]file, len(accounts))
	for i, k := range accounts {
		dirs[i] = filepath.Join(desktopDir, "claude-code-sessions", k.AccountUUID, k.OrgUUID)
		if err := os.MkdirAll(dirs[i], 0o700); err != nil {
			return 0, err
		}
		files[i] = map[string]file{}
		ents, err := os.ReadDir(dirs[i])
		if err != nil {
			return 0, err
		}
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || !strings.HasPrefix(n, "local_") || !strings.HasSuffix(n, ".json") {
				continue
			}
			p := filepath.Join(dirs[i], n)
			f := file{path: p}
			if b, err := os.ReadFile(p); err == nil {
				var v struct {
					T float64 `json:"lastActivityAt"`
				}
				if json.Unmarshal(b, &v) == nil {
					f.data, f.ts, f.ok = b, v.T, true
				}
				if st, err := os.Stat(p); err == nil {
					f.mode = st.Mode().Perm()
				}
			}
			files[i][n] = f
		}
	}

	deleted := map[string]bool{}
	for i, k := range accounts {
		for _, n := range tomb[k.AccountUUID+"/"+k.OrgUUID] {
			if _, ok := files[i][n]; !ok {
				deleted[n] = true
			}
		}
	}
	for n := range deleted {
		for i := range dirs {
			if f, ok := files[i][n]; ok {
				if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return merged, err
				}
				delete(files[i], n)
			}
		}
	}

	best := map[string]file{}
	for i := range dirs {
		for n, f := range files[i] {
			if b, ok := best[n]; f.ok && (!ok || f.ts > b.ts) {
				best[n] = f
			}
		}
	}
	names := make([]string, 0, len(best))
	for n, b := range best {
		names = append(names, n)
		for i := range dirs {
			cur, ok := files[i][n]
			if ok && (!cur.ok || cur.ts >= b.ts) { // keep unparseable files untouched
				continue
			}
			mode := b.mode
			if mode == 0 {
				mode = 0o600
			}
			if err := fsx.WriteFileAtomic(filepath.Join(dirs[i], n), b.data, mode); err != nil {
				return merged, err
			}
			merged++
		}
	}

	idx := map[string][]string{}
	for _, k := range accounts {
		idx[k.AccountUUID+"/"+k.OrgUUID] = names
	}
	out, _ := json.Marshal(idx) // cannot fail: map of string slices
	if err := os.MkdirAll(batonHome, 0o700); err != nil {
		return merged, err
	}
	return merged, fsx.WriteFileAtomic(tombPath, out, 0o600)
}
