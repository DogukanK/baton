package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/DogukanK/baton/internal/state"
)

func TestLiveStatusIgnoresDeadPids(t *testing.T) {
	home := t.TempDir()
	d := filepath.Join(home, "sessions")
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "1.json"), []byte(`{"pid":1,"entrypoint":"claude-desktop","status":"busy"}`), 0o600)
	os.WriteFile(filepath.Join(d, "2.json"), []byte(`{"pid":2,"entrypoint":"cli","status":"idle"}`), 0o600)
	os.WriteFile(filepath.Join(d, "2.abc.key"), []byte(`x`), 0o600)
	got, err := Live(home, func(pid int) bool { return pid == 2 })
	if err != nil || len(got) != 1 || got[0].PID != 2 || DesktopBusy(got) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestDesktopBusyCountsWaiting(t *testing.T) {
	if !DesktopBusy([]LiveSession{{PID: 1, Entrypoint: "claude-desktop", Status: "waiting"}}) || DesktopBusy([]LiveSession{{PID: 1, Entrypoint: "cli", Status: "busy"}, {PID: 2, Entrypoint: "claude-desktop", Status: "idle"}}) {
		t.Fatal("wrong")
	}
}

func TestInDesktop(t *testing.T) {
	live := []LiveSession{{ID: "d", Entrypoint: "claude-desktop"}, {ID: "t", Entrypoint: "cli"}, {ID: "both", Entrypoint: "cli"},
		{ID: "both", Entrypoint: "claude-desktop"}, {ID: "none"}, {Entrypoint: "claude-desktop"}}
	for _, c := range []struct {
		id, env string
		want    bool
	}{
		{"d", "", true}, {"d", "cli", true},
		{"t", "", false}, {"t", "claude-desktop", false}, // a terminal session started from a Code tab inherits its environment
		{"both", "", false}, {"both", "claude-desktop", true},
		{"none", "", false}, {"none", "claude-desktop", true},
		{"gone", "", false}, {"gone", "cli", false}, {"gone", "claude-desktop", true},
		{"", "", false}, {"", "claude-desktop", true},
	} {
		if got := InDesktop(live, c.id, c.env); got != c.want {
			t.Errorf("InDesktop(%q, %q) = %v", c.id, c.env, got)
		}
	}
}

var ka, kb = state.AccountKey{AccountUUID: "a", OrgUUID: "o"}, state.AccountKey{AccountUUID: "b", OrgUUID: "p"}

func put(t *testing.T, desk string, k state.AccountKey, name string, ts int, body string) {
	t.Helper()
	d := filepath.Join(desk, "claude-code-sessions", k.AccountUUID, k.OrgUUID)
	os.MkdirAll(d, 0o700)
	if body == "" {
		body = fmt.Sprintf(`{"lastActivityAt":%d}`, ts)
	}
	if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(desk string, k state.AccountKey, name string) string {
	b, _ := os.ReadFile(filepath.Join(desk, "claude-code-sessions", k.AccountUUID, k.OrgUUID, name))
	return string(b)
}

func TestShareNewestWins(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	put(t, desk, kb, "local_1.json", 5, "")
	put(t, desk, ka, "local_2.json", 3, "")
	put(t, desk, ka, "account-plugins-sent.json", 0, "{}")
	n, err := Share(desk, bh, []state.AccountKey{ka, kb})
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if read(desk, ka, "local_1.json") != `{"lastActivityAt":5}` || read(desk, kb, "local_2.json") == "" || read(desk, kb, "account-plugins-sent.json") != "" {
		t.Fatal("merge wrong")
	}
}

func TestShareCreatesMissingFolder(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(desk, "claude-code-sessions", "b", "p"))
	if err != nil || st.Mode().Perm() != 0o700 || read(desk, kb, "local_1.json") == "" {
		t.Fatal("folder not created or file not copied", err)
	}
}

func TestShareDeletionPropagates(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	put(t, desk, ka, "local_2.json", 1, "")
	keys := []state.AccountKey{ka, kb}
	Share(desk, bh, keys)
	os.Remove(filepath.Join(desk, "claude-code-sessions", "a", "o", "local_1.json"))
	Share(desk, bh, keys)
	if read(desk, kb, "local_1.json") != "" || read(desk, ka, "local_1.json") != "" || read(desk, kb, "local_2.json") == "" {
		t.Fatal("deletion not propagated")
	}
}

func TestShareSkipsUnparseable(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_bad.json", 0, "{oops")
	put(t, desk, kb, "local_ok.json", 1, "")
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	if read(desk, ka, "local_bad.json") != "{oops" || read(desk, kb, "local_bad.json") != "" || read(desk, ka, "local_ok.json") == "" {
		t.Fatal("unparseable handled wrong")
	}
}

func exists(desk string, k state.AccountKey, name string) bool { return read(desk, k, name) != "" }

func TestShareNewAccountWithEmptyFolderLosesNothing(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	put(t, desk, ka, "local_2.json", 2, "")
	Share(desk, bh, []state.AccountKey{ka})
	os.MkdirAll(filepath.Join(desk, "claude-code-sessions", "b", "p"), 0o700)
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []state.AccountKey{ka, kb} {
		if !exists(desk, k, "local_1.json") || !exists(desk, k, "local_2.json") {
			t.Fatal("lost sessions", k)
		}
	}
}

func TestShareNewAccountMissingFolderLosesNothing(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	Share(desk, bh, []state.AccountKey{ka})
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil || !exists(desk, ka, "local_1.json") || !exists(desk, kb, "local_1.json") {
		t.Fatal("lost sessions", err)
	}
}

func TestShareCorruptIndexDeletesNothing(t *testing.T) {
	for _, idx := range []string{"{oops", `["local_1.json"]`} {
		desk, bh := t.TempDir(), t.TempDir()
		put(t, desk, ka, "local_1.json", 1, "")
		put(t, desk, kb, "local_2.json", 1, "")
		os.WriteFile(filepath.Join(bh, "sessions-index.json"), []byte(idx), 0o600)
		if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
			t.Fatal(err)
		}
		if !exists(desk, ka, "local_2.json") || !exists(desk, kb, "local_1.json") {
			t.Fatal("deleted with index", idx)
		}
	}
}
