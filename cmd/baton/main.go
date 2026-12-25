package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/DogukanK/baton/internal/app"
	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
	"github.com/DogukanK/baton/internal/ui"
)

var version = "dev"

const usage = `usage: baton [--json] <command>

  add                       save the account Claude Code is logged in to
  login <n|email|alias>     sign in to a saved account again; the one in use stays
  list, ls                  show accounts and usage
  status                    show active accounts
  remove <n|email|alias>    forget a saved account
  disable|enable <n|email|alias>
                            leave an account out of auto-switch, or take it back in
  alias <n|email|alias> <name> | --unset
                            show the account under a short name, or its email name again
  switch [n|email|alias] [--now]
                            move Code now and Desktop when safe (no account: the one with the most room;
                            --now: restart Desktop now)
  config                    show every setting and what it does
  config <setting> [<value>|default]
                            show or change one, like baton config threshold 90
  config reset              put every setting back to its default
  order <account>...        renumber accounts: the ones named first, in that order
  daemon                    run the menu bar app and auto-switch loop
  doctor                    check that everything baton relies on looks right
  import [--disable-others] bring in accounts from claude-swap
                            (--disable-others: also turn their agents off)
  hook                      for Claude Code's StopFailure hook: marks the account full when a turn hits a limit
  hook --resume             for a second, asyncRewake StopFailure hook: wakes the session once baton has switched
  statusline                for Claude Code's status line: the active account and its 5h usage
  install                   start baton at login
  uninstall [--purge] [--yes]
                            stop starting at login (--purge: also delete ~/.baton and baton's Keychain items)
  version
`

func main() {
	args := os.Args[1:]
	jsonOut := slices.Contains(args, "--json")
	args = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == "--json" })
	// launchd is the parent when baton.app is opened from Finder; a script without a terminal gets usage
	if len(args) == 0 && !isatty.IsTerminal(os.Stdin.Fd()) && os.Getppid() == 1 {
		openedFromFinder()
		return
	}
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch args[0] {
	case "--version", "version":
		fmt.Println("baton " + version)
		return
	case "--help", "-h", "help":
		fmt.Print(usage)
		return
	case "statusline":
		statusLine()
		return
	}
	if err := run(args, jsonOut); err != nil {
		// `unknown command "foo"` needs no "bad arguments" after it; state.Find's miss gets a next step
		msg := strings.TrimSuffix(err.Error(), ": "+errUsage.Error())
		if strings.HasPrefix(msg, "no account matches") {
			msg += ". Run baton list."
		}
		fmt.Fprintln(os.Stderr, "baton:", msg)
		if errors.Is(err, errUsage) {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		os.Exit(1)
	}
}

var errUsage = errors.New("bad arguments")

// usageErr is errUsage with what was wrong, printed before the usage text.
func usageErr(hint string) error { return fmt.Errorf("%s: %w", hint, errUsage) }

// configCmd shows the settings, or shows or changes the one in rest. With --json it always prints them all.
func configCmd(a *app.App, rest []string, jsonOut bool) error {
	text := func(c state.Config) string {
		if names := a.Store.UnknownSettings(); len(names) > 0 {
			return app.ConfigText(c) + "\nNothing reads this in settings.json: " + strings.Join(names, ", ") + "\n"
		}
		return app.ConfigText(c)
	}
	if len(rest) == 1 && rest[0] == "reset" {
		if err := a.ResetConfig(); err != nil {
			return err
		}
		text = func(c state.Config) string {
			if c.KeepSessions {
				return "Every setting is back to its default, except sessions: you turned that on in Claude Code's settings yourself.\n"
			}
			return "Every setting is back to its default.\n"
		}
	} else if _, err := a.Store.Settings(); err != nil {
		return fmt.Errorf("%w.\nFix it in %s, or run `baton config reset`.", err, filepath.Join(paths.Home(), "settings.json"))
	} else if len(rest) > 0 {
		x, err := app.FindSetting(rest[0])
		if err != nil {
			return err
		}
		text = func(c state.Config) string { return app.SettingText(x, c) }
		if len(rest) > 1 {
			if err := a.Configure(x.Name, strings.Join(rest[1:], " ")); err != nil { // "5 minutes" needs no quotes
				return err
			}
			text = func(c state.Config) string { return x.Name + " is now " + x.Text(c) + ".\n" }
		}
	}
	c, err := a.Config()
	if err != nil {
		return err
	}
	if jsonOut {
		return emit(app.ConfigValues(c))
	}
	fmt.Print(text(c))
	return nil
}

func emit(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func run(args []string, jsonOut bool) error {
	a, err := app.New(version)
	if err != nil {
		return err
	}
	rest := args[1:]
	switch args[0] {
	case "add":
		if len(rest) != 0 {
			return usageErr("add takes no arguments: it saves the account Claude Code is logged in to now")
		}
		a.Notify = func(text string) { fmt.Println(text) }
		acct, err := a.Add(context.Background())
		if err != nil {
			return err
		}
		switch name := a.AccountName(acct.Key); {
		case acct.HasDesktop:
			fmt.Printf("Added %d  %s (Code and Desktop).\n", acct.Slot, name)
		case app.DesktopElsewhere(acct):
			fmt.Printf("Added %d  %s. Claude Desktop is on another account, so only Claude Code was saved. "+
				"Sign Desktop in to this account and run baton add again.\n", acct.Slot, name)
		default:
			fmt.Printf("Added %d  %s for Claude Code.\n", acct.Slot, name)
		}
	case "login":
		if len(rest) != 1 {
			return usageErr("login needs one account: its number, email or alias")
		}
		return loginCmd(a, rest[0])
	case "list", "ls":
		if len(rest) != 0 {
			return errUsage
		}
		return listCmd(a, jsonOut)
	case "status":
		if len(rest) != 0 {
			return errUsage
		}
		s, err := a.Status()
		if err != nil {
			return err
		}
		if jsonOut {
			return emit(s)
		}
		fmt.Printf("Claude Code:    %s\nClaude Desktop: %s\n", orNone(s.ActiveCode), orNone(s.ActiveDesktop))
		if s.CodeNote != "" {
			fmt.Println(s.CodeNote)
		}
		if s.PendingReason != "" {
			fmt.Println("Pending:", s.PendingReason)
		}
		if s.DesktopPaused != "" {
			fmt.Println(s.DesktopPaused)
		}
		if s.Update != "" {
			fmt.Printf("Update:         baton %s is available (auto-update %s)\n", s.Update, onOff(s.AutoUpdate))
		} else {
			fmt.Printf("Auto-update:    %s\n", onOff(s.AutoUpdate))
		}
		for _, r := range s.Accounts {
			fmt.Println(app.FormatRow(r, time.Now()))
		}
	case "remove", "disable", "enable", "alias":
		return accountCmd(a, args[0], rest)
	case "order":
		if len(rest) == 0 {
			return usageErr("order needs the accounts to put first, like: baton order 2 1")
		}
		if err := a.SetOrder(rest); err != nil {
			return err
		}
		return listCmd(a, jsonOut)
	case "config":
		return configCmd(a, rest, jsonOut)
	case "switch":
		a.LogToFile() // the switch and its hook scripts show up in baton.log
		return switchCmd(a, rest, jsonOut)
	case "hook":
		a.LogToFile()
		switch {
		case len(rest) == 0:
			return a.ClaudeHook(os.Stdin)
		case len(rest) == 1 && rest[0] == "--resume":
			msg, err := a.ResumeAfterSwitch(os.Stdin)
			if err != nil || msg == "" {
				return err
			}
			fmt.Fprintln(os.Stderr, msg)
			os.Exit(2) // asyncRewake: exit 2 wakes the session with stderr as its message
		}
		return errUsage
	case "daemon":
		if len(rest) != 0 {
			return errUsage
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		a.Notify, a.NotifyDesktop, a.NotifySignIn, a.NotifySwitched = ui.Notify, ui.NotifyDesktop, ui.NotifySignIn, ui.NotifySwitched
		a.AskKeepSessions = ui.AskKeepSessions
		c, _ := a.Config() // unreadable: the defaults
		ui.SetLanguage(c.Language)
		err := a.RunDaemon(ctx, ui.NewMenu(a))
		if errors.Is(err, app.ErrDaemonRunning) {
			fmt.Println(err)
			return nil
		}
		return err
	case "doctor":
		if len(rest) != 0 {
			return errUsage
		}
		return doctorCmd(a)
	case "import":
		if len(rest) > 1 || (len(rest) == 1 && rest[0] != "--disable-others") {
			return errUsage
		}
		// Ctrl-C stops between accounts; Import still puts claude-swap back on its active account
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		return a.Import(ctx, os.Stdout, len(rest) == 1)
	case "install":
		if len(rest) != 0 {
			return errUsage
		}
		text, err := installCmd(a, os.Getenv("PATH"))
		if err != nil {
			return err
		}
		fmt.Print(text)
	case "uninstall":
		purge, yes := false, false
		for _, s := range rest {
			switch s {
			case "--purge":
				purge = true
			case "--yes":
				yes = true
			default:
				return errUsage
			}
		}
		if purge && !yes {
			fmt.Print("This deletes ~/.baton and the logins baton saved in the Keychain. Claude Code and Desktop stay signed in. Type yes to continue: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if strings.TrimSpace(line) != "yes" {
				return errors.New("nothing removed")
			}
		}
		err := a.Uninstall(purge)
		if err != nil && !errors.Is(err, app.ErrSettingStays) {
			return err // the baton command stays, to run this again
		}
		if exe, err := selfPath(); err == nil {
			a.UnlinkCLI(exe)
		}
		fmt.Println("baton won't start at login anymore.")
		return err
	default:
		return fmt.Errorf("unknown command %q: %w", args[0], errUsage)
	}
	return nil
}

// loginCmd gives a saved account a new login through Claude Code's own sign-in.
func loginCmd(a *app.App, query string) error {
	x, err := a.Store.Find(query)
	if err != nil {
		return err
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		return errors.New("The claude command isn't on your PATH. Log in to Claude Code with the account, then run baton add.")
	}
	a.Notify = func(text string) { fmt.Println(text) }
	name := a.AccountName(x.Key)
	fmt.Printf("Sign in to %s in the browser.\n", name)
	// Ctrl-C or a closed Terminal window ends the sign-in, not baton: it still has to clean up
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	in, err := a.SignIn(context.Background(), x.Key, func(configDir, email string) error {
		c := exec.CommandContext(ctx, claude, "auth", "login", "--email", email)
		c.Env = codeauth.SignInEnv(os.Environ(), configDir)
		c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
		c.WaitDelay = 5 * time.Second // then it is killed
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("claude auth login didn't finish: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if in.Key != x.Key {
		fmt.Printf("You signed in to %s, not to %s. baton saved that one.\n", a.AccountName(in.Key), name)
	} else {
		fmt.Printf("%s works again.\n", name)
	}
	return nil
}

// accountCmd runs remove, disable, enable and alias, and says what changed.
func accountCmd(a *app.App, cmd string, rest []string) error {
	ok := len(rest) == 1
	if cmd == "alias" {
		ok = len(rest) == 2
	}
	if !ok {
		if cmd == "alias" {
			return usageErr("alias needs an account and a name (or --unset), like: baton alias 1 main")
		}
		return usageErr(cmd + " needs one account: its number, email or alias")
	}
	acct, err := a.Store.Find(rest[0])
	if err != nil {
		return err
	}
	name := a.AccountName(acct.Key)
	switch cmd {
	case "remove":
		if err := a.Remove(rest[0]); err != nil {
			return err
		}
		fmt.Printf("Removed %d  %s.\n", acct.Slot, name)
	case "disable", "enable":
		if err := a.SetDisabledKey(acct.Key, cmd == "disable"); err != nil {
			return err
		}
		verb := map[string]string{"disable": "skips", "enable": "uses"}[cmd]
		fmt.Printf("Auto-switch now %s %s.\n", verb, name)
	case "alias":
		alias := strings.TrimSpace(rest[1])
		if alias == "--unset" {
			alias = ""
		}
		if err := a.SetAlias(rest[0], alias); err != nil {
			return err
		}
		if alias == "" {
			fmt.Printf("Account %d is called %s again.\n", acct.Slot, a.AccountName(acct.Key))
		} else {
			fmt.Printf("Account %d is now called %s.\n", acct.Slot, alias)
		}
	}
	return nil
}

// installCmd installs the LaunchAgent and links the command, and returns what to tell the user. pathList is the
// PATH the user's Terminal has, to tell whether the command's folder needs adding.
func installCmd(a *app.App, pathList string) (string, error) {
	exe, err := selfPath()
	if err != nil {
		return "", err
	}
	if err := a.Install(exe); err != nil {
		return "", err
	}
	text := "baton will start at login, and is running now.\n"
	switch link, err := a.LinkCLI(exe); {
	case err != nil:
		text += "The baton command wasn't linked: " + err.Error() + "\n"
	case link != "":
		text += "The baton command is at " + link + ".\n"
		if dir := filepath.Dir(link); !slices.Contains(filepath.SplitList(pathList), dir) {
			text += pathHint(dir, os.Getenv("HOME"))
		}
	}
	return text, nil
}

// pathHint tells how to put dir on the PATH of new Terminal windows.
func pathHint(dir, home string) string {
	if home != "" && strings.HasPrefix(dir, home+"/") {
		dir = "$HOME" + strings.TrimPrefix(dir, home)
	}
	return fmt.Sprintf("Its folder is not on your PATH. To use the baton command, run this, then open a new Terminal window:\n"+
		"  echo 'export PATH=\"%s:$PATH\"' >> ~/.zprofile\n", dir)
}

// statusLine prints one line for Claude Code's status bar. It never fails loudly: on any error it prints nothing
// and exits 0. Claude Code's JSON on stdin is read and dropped: baton can't tell which account a session is on.
func statusLine() {
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		io.Copy(io.Discard, io.LimitReader(os.Stdin, 1<<20))
	}
	a, err := app.New(version)
	if err != nil {
		return
	}
	if rows, err := a.List(); err == nil {
		if s := app.StatusLine(rows); s != "" {
			fmt.Println(s)
		}
	}
}

// doctorCmd prints the checklist; only a failed check (not a warning) makes it exit non-zero.
func doctorCmd(a *app.App) error {
	a.AskLogin(context.Background())
	failed := 0
	for _, c := range doctor.Run(a.DoctorEnv()) {
		mark := "✓"
		switch {
		case c.Warn:
			mark = "!"
		case !c.OK:
			mark, failed = "✗", failed+1
		}
		line := mark + " " + c.Name
		if c.Detail != "" {
			line += ": " + c.Detail
		}
		fmt.Println(line)
	}
	if failed > 0 {
		return fmt.Errorf("%d checks failed", failed)
	}
	return nil
}

func switchCmd(a *app.App, rest []string, jsonOut bool) error {
	var query string
	now := false
	for _, s := range rest {
		switch {
		case s == "--now":
			now = true
		case query != "" || strings.HasPrefix(s, "-"):
			return usageErr("switch takes at most one account, and --now")
		default:
			query = s
		}
	}
	ctx := context.Background()
	a.FollowCodeLogin(ctx) // a /login since the last switch, with no daemon to notice it
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	var to state.AccountKey
	finish := query == "" && now && st.PendingDesktop != nil // only the waiting Desktop switch: Claude Code stays put
	switch {
	case finish:
		to = *st.PendingDesktop
	case query == "":
		k, err := a.BestTarget()
		if err != nil {
			return err
		}
		to = k
	default:
		acct, err := a.Store.Find(query)
		if err != nil {
			return err
		}
		to = acct.Key
	}
	if !jsonOut {
		a.Notify = func(text string) { fmt.Println(text) }
	}
	if !finish {
		do := a.SwitchCode
		if now {
			do = a.SwitchNow
		}
		if err := do(ctx, to); err != nil {
			return err
		}
	}
	moved := true
	if after, err := a.Store.State(); err == nil {
		moved = !after.LastSwitch.Equal(st.LastSwitch)
	}
	var codeErr error
	if !finish && !moved { // baton's state said Claude Code is there already: only say so when it is true
		codeErr = a.CheckCode(to)
	}
	switched, reason, err := a.TryDesktop(ctx, now)
	if jsonOut {
		after, serr := a.Store.State()
		if serr != nil {
			return errors.Join(err, serr)
		}
		if jerr := emit(map[string]any{"to": a.AccountName(to), "desktopSwitched": switched, "desktopPending": after.PendingDesktop != nil, "desktopReason": reason}); jerr != nil {
			return jerr
		}
		return errors.Join(codeErr, err)
	}
	switch {
	case finish, codeErr != nil:
	case !moved:
		fmt.Printf("Claude Code is already on %s.\n", a.AccountName(to))
	default:
		fmt.Printf("Claude Code switched to %s.\n", a.AccountName(to))
	}
	reason = strings.TrimSuffix(reason, ".")
	switch {
	case switched:
		fmt.Println("Claude Desktop switched.")
	case reason == "":
		if finish && err == nil {
			fmt.Printf("Claude Desktop is already on %s.\n", a.AccountName(to))
		}
	case now:
		fmt.Printf("Claude Desktop didn't switch: %s.\n", reason)
	default:
		hint := " Run baton switch --now to restart it now."
		if inside, _ := a.Desktop.Inside(); inside { // not from here
			hint = ""
		}
		fmt.Printf("Claude Desktop will follow: %s.%s\n", reason, hint)
	}
	return errors.Join(codeErr, err)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// openedFromFinder handles a double-click on baton.app: there is no terminal, so it installs the LaunchAgent, which
// starts the menu bar app, and shows the result in a dialog (a notification posted right before exit can be lost).
func openedFromFinder() {
	a, err := app.New(version)
	text := ""
	ui.SetLanguage(state.LanguageAuto)
	if err == nil {
		if c, err := a.Config(); err == nil {
			ui.SetLanguage(c.Language)
		}
		text, err = installCmd(a, shellPath())
	}
	if err != nil {
		ui.Alert("baton couldn't start: " + err.Error())
		os.Exit(1)
	}
	ui.Alert(strings.Replace(text, "and is running now", "and is running in the menu bar now", 1))
}

// shellPath is the PATH a new Terminal window gets. A Finder launch only has launchd's short PATH.
func shellPath() string {
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// the rc files may print, so the PATH goes on a line of its own at the end
	cmd := exec.CommandContext(ctx, sh, "-ilc", `printf '\n%s' "$PATH"`)
	cmd.WaitDelay = time.Second // a background job from the rc files can keep stdout open after the shell is done
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return os.Getenv("PATH")
	}
	return string(out[strings.LastIndexByte(string(out), '\n')+1:])
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func listCmd(a *app.App, jsonOut bool) error {
	rows, err := a.List()
	if err != nil {
		return err
	}
	if jsonOut {
		return emit(rows)
	}
	if len(rows) == 0 {
		fmt.Println("No accounts yet. Log in to Claude Code with one, then run baton add.")
	}
	for _, r := range rows {
		fmt.Println(app.FormatRow(r, time.Now()))
	}
	return nil
}

// selfPath is the running binary with symlinks resolved, so a LaunchAgent or a link points at the real file.
func selfPath() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "", fmt.Errorf("couldn't find the baton binary: %w", err)
	}
	return exe, nil
}
