package l10n

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTurkish(t *testing.T) {
	for in, want := range map[string]string{
		"":                 "",
		"main@example.com": "main@example.com",
		"Added my work.":   "my work hesabı eklendi.",
		"a. b is at 90% of its weekly limit. baton moves Claude Code to c at 95%.": "a. b hesabının haftalık limiti %90 doldu. Kullanım %95 olunca baton Claude Code'u c hesabına geçirir.",
		"baton updated to 1.2.3. Fixes a crash":                                    "baton 1.2.3 sürümüne güncellendi. Fixes a crash",
		"baton updated to 1.2.3. Added a Turkish interface.":                       "baton 1.2.3 sürümüne güncellendi. Added a Turkish interface.", // from GitHub
		"All accounts are nearly full. First reset: Me at Work at 13:00":           "Bütün hesaplar dolmak üzere. İlk yenilenen: Me at Work, 13:00",
		"Added J. R. at work.":                           "J. R. at work hesabı eklendi.",
		"Claude Code: work → a removed account (by you)": "Claude Code: work → kaldırılan bir hesap (siz)",
		"Resets: 5h in 2h 30m · Opus 4 in 2d 3h":         "Yenilenme: 5 sa limiti 2 sa 30 dk sonra · Opus 4 limiti 2 gün 3 sa sonra",
		"Opus 4 limit at 96%":                            "Opus 4 limiti: %96",
		"Claude Desktop 2.0 isn't tested yet and the Desktop folder check didn't pass: can't read /Users/x/Library/Application Support/Claude": "Claude Desktop 2.0 henüz denenmedi ve Desktop klasörü denetimi geçmedi: okunamadı: /Users/x/Library/Application Support/Claude",
		"Postpone 1 hour 30 minutes": "1 saat 30 dakika ertele",
		"Wait 30 Minutes":            "30 dakika bekle",
		"10 points":                  "10 puan",
		"weekly limit at 96%":        "haftalık limit: %96",
		"Added work. A session stopped by the limit goes on by itself.": "work hesabı eklendi. Limitte duran oturum kendiliğinden devam eder.",
		"baton updated to 1.2.3.":                   "baton 1.2.3 sürümüne güncellendi.",
		"Desktop switch waiting: retrying at 14:30": "Desktop geçişi bekliyor: yeniden deneme 14:30",
	} {
		if got, ok := Turkish(in); !ok || got != want {
			t.Errorf("%q gives %q, %v, want %q", in, got, ok, want)
		}
	}
	// a detail that isn't known stays, and what is around it is translated
	if got, ok := Turkish("baton couldn't start: open x: no such file"); ok || got != "baton başlatılamadı: open x: no such file" {
		t.Errorf("%q, %v", got, ok)
	}
	if Text("Save") != "Save" {
		t.Error("translated without being asked")
	}
	SetTurkish(true)
	defer SetTurkish(false)
	if Text("Save") != "Kaydet" {
		t.Error("not translated")
	}
}

// A text that is almost all sentences must not take forever.
func TestLongText(t *testing.T) {
	start := time.Now()
	if out, ok := Turkish(strings.Repeat("Added x. ", 100) + "zz zz"); ok {
		t.Error(out)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Error(took)
	}
}

func TestEntries(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range tr {
		if seen[e[0]] {
			t.Errorf("twice: %q", e[0])
		}
		seen[e[0]] = true
		names := func(s string) (n []string) {
			for _, h := range hole.FindAllStringSubmatch(s, -1) {
				n = append(n, h[1])
			}
			slices.Sort(n)
			return n
		}
		if in, out := names(e[0]), names(e[1]); !slices.Equal(in, out) || len(slices.Compact(in)) != len(out) {
			t.Errorf("%q has %v, %q has %v", e[0], in, e[1], out)
		}
		if strings.ContainsAny(e[1], ";—") || strings.Contains(e[1], ", ama") || e[1] == "" {
			t.Errorf("%q", e[1])
		}
	}
}

// Every text that internal/ui has itself is translated. That package only builds on a Mac, so this reads its source.
func TestTextsOfTheUI(t *testing.T) {
	files, err := filepath.Glob("../ui/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	found := 0
	for _, p := range files {
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			name := ""
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			l, ok := c.Args[0].(*ast.BasicLit)
			if !ok || l.Kind != token.STRING {
				return true
			}
			s, _ := strconv.Unquote(l.Value)
			switch name {
			case "tr":
				found++
				if _, ok := Turkish(s); !ok {
					t.Errorf("%s: %q", p, s)
				}
			case "AddMenuItem", "AddSubMenuItem", "AddMenuItemCheckbox":
				t.Errorf("%s: %q doesn't go through tr", p, s)
			}
			return true
		})
	}
	if found < 10 {
		t.Errorf("only %d texts found", found)
	}
	for _, s := range []string{
		"baton Settings", "Cancel", "Save", "Custom…", "Advanced", // the window's words
		// and the texts that are put together
		"Update baton to 1.2.3", "Continue a chat from work", "Postpone 30 minutes", "Claude Code is on work now.",
		"Claude Code is back on work. baton leaves it again once it's used up.", "baton couldn't start: baton is already running.",
		"baton couldn't take the shortcut ⌃⌥B. Another app may have it: pick other keys in baton's Settings.",
	} {
		if _, ok := Turkish(s); !ok {
			t.Error(s)
		}
	}
}
