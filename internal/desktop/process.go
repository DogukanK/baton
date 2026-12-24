package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ErrQuitRefused: Desktop was asked to quit but is still running after the timeout (usually a dialog is open).
var ErrQuitRefused = errors.New("Claude Desktop did not quit")

type Process interface {
	Running() (bool, error) // error when pgrep itself fails; only its "no match" exit means not running
	Inside() (bool, error)  // whether Desktop started this process: then quitting it ends this process too
	// Quit asks Desktop to quit and waits until it has, then 1 s more so cookies flush. Desktop asks the user first when
	// it still has work; force skips that question. Once ctx ends, because baton itself has to, it gives up after QuitGrace.
	Quit(ctx context.Context, force bool) error
	// Commands counts what quitting Desktop would end besides its chats: commands Claude left running in the background,
	// and those in the Code tab's terminals.
	Commands() (int, error)
	Launch() error
	Activate() error
}

// sysProcess drives the real app; its funcs are swapped in tests so the real app is never touched.
type sysProcess struct {
	run   func(ctx context.Context, name string, args ...string) error
	out   func(ctx context.Context, name string, args ...string) ([]byte, error) // run with its output
	sleep func(time.Duration)
}

const (
	termAfter   = 3 * time.Second // how long the AppleScript quit gets before SIGTERM
	quitTimeout = 2 * time.Minute // what Desktop finishes before it is gone can take it 100 s
	// QuitGrace is how much longer a quit may take once baton has to end too. launchd gives it a minute for that and for
	// the rest of the switch.
	QuitGrace = 30 * time.Second
)

func SystemProcess() Process {
	return sysProcess{
		run: func(ctx context.Context, name string, args ...string) error {
			return exec.CommandContext(ctx, name, args...).Run()
		},
		out: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output()
		},
		sleep: time.Sleep,
	}
}

// Running also finds the Desktop this process was started from: pgrep and pkill leave their own ancestors out without -a.
func (p sysProcess) Running() (bool, error) { return p.pgrep("-a") }

func (p sysProcess) Inside() (bool, error) {
	running, err := p.Running()
	if err != nil || !running {
		return false, err
	}
	another, err := p.pgrep()
	return !another && err == nil, err
}

func (p sysProcess) pgrep(opts ...string) (bool, error) {
	return matched(p.run(context.Background(), "/usr/bin/pgrep", append(opts, mainProcess()...)...))
}

// mainProcess is the exact name, so any install location but not the helpers, and this user's.
func mainProcess() []string { return []string{"-U", strconv.Itoa(os.Getuid()), "-x", "Claude"} }

// matched reads pgrep's error: only its "no match" exit is a no.
func matched(err error) (bool, error) {
	var ee interface{ ExitCode() int }
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		return false, nil
	}
	return false, fmt.Errorf("pgrep: %w", err)
}

func (p sysProcess) Commands() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pids, err := p.out(ctx, "/usr/bin/pgrep", append([]string{"-a"}, mainProcess()...)...)
	if running, err := matched(err); err != nil || !running {
		return 0, err
	}
	ps, err := p.out(ctx, "/bin/ps", "-axww", "-U", strconv.Itoa(os.Getuid()), "-o", "pid=,ppid=,tty=,command=")
	if err != nil {
		return 0, fmt.Errorf("ps: %w", err)
	}
	return commands(string(ps), strings.Fields(string(pids))), nil
}

// commands counts the commands below the processes desktops in ps's list of pid, parent, terminal and command line. The
// shell Claude runs a command in starts with a snapshot of the user's own. A terminal has its shell alone while nothing
// runs in it.
func commands(ps string, desktops []string) (n int) {
	type process struct {
		pid, tty string
		claudes  bool // a command of Claude's
	}
	children := map[string][]process{}
	for line := range strings.Lines(ps) {
		if f := strings.Fields(line); len(f) > 3 {
			children[f[1]] = append(children[f[1]], process{f[0], f[2], strings.Contains(line, "shell-snapshots")})
		}
	}
	var count func(parent process)
	count = func(parent process) {
		for _, c := range children[parent.pid] {
			if c.claudes || c.tty != "??" && c.tty == parent.tty {
				n++
				continue // what it started belongs to it
			}
			count(c)
		}
	}
	for _, pid := range desktops {
		count(process{pid: pid})
	}
	return n
}

func (p sysProcess) Quit(ctx context.Context, force bool) error {
	running, err := p.Running()
	if err != nil || !running {
		return err // never send quit to an app that is not running
	}
	// Desktop may answer the Apple Event with -128 (user canceled) when Code sessions are open; SIGTERM then quits it gracefully.
	// osascript waits for Desktop's answer (a dialog) or for macOS's permission prompt, so it is cut off after termAfter.
	start := time.Now()
	ask, cancel := context.WithTimeout(context.Background(), termAfter)
	osErr := p.run(ask, "/usr/bin/osascript", "-e", `quit app "Claude"`)
	cancel()
	termed, limit := false, quitTimeout
	for waited := time.Since(start).Truncate(time.Second); ; waited += time.Second {
		if running, err = p.Running(); err != nil {
			return err
		}
		if !running {
			p.sleep(time.Second)
			return nil
		}
		if force && !termed && (osErr != nil || waited >= termAfter) {
			termed = true
			// same exact-name, current-uid match as Running(): main process only, never helpers or other users; plain TERM, never KILL
			p.run(context.Background(), "/usr/bin/pkill", append([]string{"-TERM", "-a"}, mainProcess()...)...)
		}
		if ctx.Err() != nil {
			limit = min(limit, waited+QuitGrace) // the first round after ctx ended counts: later ones only give more
		}
		if waited >= limit {
			return ErrQuitRefused
		}
		p.sleep(time.Second)
	}
}

// Launch opens Desktop in the background (-g), so a switch never takes focus from what you are doing.
func (p sysProcess) Launch() error {
	return p.run(context.Background(), "/usr/bin/open", "-g", "-a", "Claude")
}

// Frontmost reports whether Claude Desktop is the app in front. lsappinfo needs no Accessibility permission.
func Frontmost() (bool, error) {
	asn, err := exec.Command("/usr/bin/lsappinfo", "front").Output()
	if err != nil {
		return false, err
	}
	out, err := exec.Command("/usr/bin/lsappinfo", "info", "-only", "bundleID", strings.TrimSpace(string(asn))).Output()
	if err != nil {
		return false, err
	}
	return strings.Contains(string(out), `"com.anthropic.claudefordesktop"`), nil
}

func (p sysProcess) Activate() error {
	return p.run(context.Background(), "/usr/bin/osascript", "-e", `tell application "Claude" to activate`)
}
