package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// hookTimeout bounds each switch hook; a var so tests can shorten it.
var hookTimeout = 10 * time.Second

// runHook runs ~/.baton/hooks/<name> with BATON_FROM, BATON_TO (account uuids) and BATON_KIND=code, if it exists
// and is executable. Its output goes to baton.log. A missing hook is not an error.
func (a *App) runHook(name string, from, to state.AccountKey) error {
	p := filepath.Join(paths.Home(), "hooks", name)
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, p)
	cmd.Env = append(os.Environ(), "BATON_FROM="+from.AccountUUID, "BATON_TO="+to.AccountUUID, "BATON_KIND=code")
	// its own process group, killed whole on timeout, so a child holding the output pipe can't keep baton waiting
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if s := strings.TrimSpace(string(out)); s != "" {
		if len(s) > 2000 {
			s = s[:2000] + "..."
		}
		a.logf("%s hook: %s", name, s)
	}
	if ctx.Err() != nil {
		err = errors.New("timed out")
	}
	if err != nil {
		a.logf("%s hook: %v", name, err)
		return fmt.Errorf("~/.baton/hooks/%s failed (%v)", name, err)
	}
	return nil
}
