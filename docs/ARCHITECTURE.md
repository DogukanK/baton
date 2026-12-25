# How baton works

baton is a single Go binary. `baton daemon` hosts the menu bar item and the poll loop. Every other subcommand works on the same files directly, so the CLI works with or without the daemon running.

## Packages

| Package | Job |
|---|---|
| `cmd/baton` | argument parsing and output; no logic |
| `internal/app` | wires everything: add, switch, poll, handoff, import, install. `App` is the one object the CLI and the menu call |
| `internal/engine` | pure decisions: when to switch, which account is best, whether Desktop may restart now. No I/O, so it's where most tests live |
| `internal/state` | `~/.baton/*.json` (accounts, state, usage, settings), with file locks |
| `internal/keychain` | the login Keychain through `/usr/bin/security`, plus an in-memory fake for tests |
| `internal/codeauth` | Claude Code's Keychain item, `~/.claude.json`, and the lock Claude Code itself uses |
| `internal/desktop` | Claude Desktop's login files, snapshots, whether a login still works, cookie decryption, quit and relaunch |
| `internal/sessions` | sessions: which are busy or stopped at a limit, merging the Code tab's across accounts, and Desktop's list of chats that go on by themselves |
| `internal/oauth` | usage, profile and token refresh against Anthropic's OAuth endpoints |
| `internal/chats` | read-only claude.ai client and the Markdown rendering for handoff |
| `internal/doctor` | checks every assumption above against the installed Claude apps |
| `internal/l10n` | what baton shows, in Turkish |
| `internal/ui` | the systray menu, the Settings window and notifications (cgo) |

## Data

Everything lives in `~/.baton/` (mode 0700). Secrets live in the Keychain, never in these files.

- `accounts.json`: email, account and org ids, alias, disabled flag
- `state.json`: active account for Code and for Desktop, a Claude Code switch in progress, a pending Desktop switch, whether a restore of Desktop's login was cut off, whether the login it got last still has to prove that it works, which stopped chats went on after a switch, backoffs, the last update check and what it found, a failed auto-update, the version that last ran
- `update/`: a release download while it is checked; deleted right after
- `usage.json`: last usage reading per account
- `history.json`: the last 20 switches, by account id, with why each happened. Only the Settings window reads it
- `settings.json`: every setting but two (see [Settings](#settings)): auto-switch is in `state.json`, and `sessions` in `~/.claude/settings.json`
- `desktop/<account uuid>/`: that account's saved Desktop login
- `backups/`: the first `baton add` saves Claude Code's login in the Keychain as `backup:<time>` and copies Desktop's login to `backups/<time>/desktop`. A Desktop login baton can't file under an account is copied to `backups/<time>-unsaved-<account uuid>` before a switch replaces it, and the Code tab entries of deleted chats to `backups/<time>-chats`; those copies are kept 30 days (`keep`)
- Keychain, service `baton`, account `<account uuid>:<org uuid>:code`: that account's Claude Code token. `<same>-spare` holds other logins of that account while baton can't tell which one works

An account is the pair of account id and org id, because limits are per subscription and one login can sit in several orgs.

## Settings

`state.AllSettings` is one table with a row for each setting: its name in `baton config`, its label and tab, what it does, its default, what it takes and its key in `settings.json`. The file, the command and the Settings window are made from it. `App.SettingsTabs` turns it into tabs and rows, and `internal/ui/settings_darwin.m` shows those without knowing any setting. A row can be `Advanced`, which folds it away, and can say with `Unused` when it does nothing, which greys it out. A new setting is a field in `state.Settings`, a row, and the code that goes by it; tests fail when a field has no row or the README doesn't list it.

Every text is made in English, and the command line, `baton.log` and the state files keep it. Only `internal/ui` shows texts in the user's language: whatever it shows goes through `l10n.Text`, which looks it up in `internal/l10n/tr.go`. An entry can have a name or a number in braces, and a text of several sentences or lines is translated piece by piece. What has no entry stays in English. The tests that read notices, the menu and the Settings window fail when one is missing.

The numbers in this document are the defaults, with the setting's name behind them. A number or a time out of range in `settings.json` counts as the nearest one in it. With any other value baton can't read, it does nothing by itself, since it can't know what the user wants, and says so in the menu, in a notification and in the doctor. A name in the file can be the setting's key or its name in `baton config`, in any case. One that nothing reads doesn't stop baton, because another version may have written it, and stays when baton saves the file, but a notification, the doctor and `baton config` name it.

Some things are fixed on purpose:

- `refresh` is never under 3 minutes: the usage endpoint takes about 28 requests an hour per account and then refuses for about an hour.
- `poll` is never over 3 minutes: `baton hook --resume` waits 4 minutes for a switch.
- A single model's weekly limit counts as used up at 95%, whatever the switch point is. That one is about the whole account.
- How long baton waits for Claude's apps: 2 minutes for Desktop to quit, 10 before it asks again after a refusal, 35 seconds for Claude Code to see a new login. They follow from how those apps work.
- What went wrong is tried again sooner than the user's own time between two that work: reading an account's usage after 3 minutes, an automatic switch after 5, looking for an update after an hour.

## A switch

1. **Decide.** The daemon ticks every minute (`poll`) and reads each enabled account's usage every 3 minutes (`refresh`), also near the limit, where a refusal for asking too often would leave baton blind. If the active account crosses the switch point (95%, `threshold`; the 7-day limit can have its own, `weekly`), the engine picks the account with the most room (`strategy`), taking one whose weekly limit for a single model is full only when no other has room. It stays when the active account has room again within 15 minutes (`stay`): Claude waits at a limit and goes on after the reset, and a change of login ends that wait. With `autocontinue` on it doesn't stay, because the resume hook wakes the session after the switch, also where Claude's own wait is turned off. Each hook notes its session and its own process id in `state.json`, and the notification about the switch goes by that too. A session needs the user once its hook has ended without a switch, when Claude Code asks about the new account first, and at a limit more than a day before its reset, where Claude Code opens a menu. One such session is enough to stay. While no open session is known to have stopped, baton goes by whether the hook is set up and that question is off. A pause after each switch (`cooldown`; once work has stopped, 5 minutes at most) and a `margin` below the switch point stop it from flapping; at a real limit the margin is dropped, and when no account is under a low switch point, one under 95% will do, and so will the active one after its reset. After **Switch Back** (`stay` in `state.json`) it leaves the account only when work on it stops, until the limit that was nearly full resets. A refused or failed reading keeps its last numbers until the window's reset time, because usage only grows inside a window.

   `baton hook`, run by Claude Code's `StopFailure` hook, marks the account the moment a turn stops on a limit: Desktop's account for a session in Desktop's Code tab, else Claude Code's. It tells the two apart by the session's entry in `~/.claude/sessions`, or by `CLAUDE_CODE_ENTRYPOINT`; neither is documented, so a session it can't place counts as Claude Code's. Which limit it was and when it resets stands in the last line of the session's transcript. A stop at one model's weekly limit marks only that model, and then only an account with room for that model will do. A server that is merely busy marks nothing.
2. **Code, right away.** Under Claude Code's own lock, baton saves the live token back to the account it belongs to, writes the target's token into Claude Code's Keychain item, and updates `~/.claude.json`. Running Claude Code sessions pick it up within about 30 s, the time Claude Code caches its login; `baton hook --resume` waits that long before it wakes a session. Claude Code 2.1.339 and later first asks whether an open session may go on with another account, unless `CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1` is set. The daemon asks the user once and, on a yes, adds that to `~/.claude/settings.json` (`internal/app/keepsessions.go`), and `baton doctor` checks it. `baton login` (`internal/app/signin.go`) changes nothing here: it runs Claude Code's own `claude auth login` with an empty `CLAUDE_CONFIG_DIR`. Claude Code keeps the login of such a folder in a Keychain item named after a hash of its path, and the account in the folder's own `.claude.json`, so open sessions and switches go on meanwhile. baton files that login under its account and deletes the folder and the item. Only when Claude Code is on that very account, or logged out from it, does it get the new login too (`codeauth.Renew`). A login in use that nobody can tell the owner of stays, and baton says so.
3. **Desktop, when it's safe.** With `desktop` off this step is left out, unless you ask for it by name, and a switch that was waiting goes away. So does one of baton's own when you turn auto-switch off. Desktop has to restart to change accounts, so the switch waits until no Code tab session is busy, Desktop is in the background or you haven't touched the keyboard or mouse for a minute (`away`), the current Desktop account is actually out of room and the next one is not, and the advance notice has passed: 2 minutes (`notice`), or 10 when a chat waits for an answer (`chatnotice`). With `desktop` on ask it waits for your yes instead of the notice. A switch you start yourself skips the out-of-room conditions. You can postpone it (`postpone`) or force it from the menu or the notification.
   - Desktop has its own trigger. It normally follows Claude Code, but when the two are on different accounts, `engine.DecideDesktop` moves Desktop once the account it is on reaches the threshold.
   - It may go before that account is full, if the restart disturbs nothing: no input for 5 minutes (`quiet`), all Code tab sessions idle for as long, and no command below Desktop in `ps`, neither one Claude left in the background nor one in a terminal tab. baton only asks Desktop to quit then, and only once per switch. Each time the user comes back between the notice and the restart, the next quiet moment has to be twice as long, until that account has room again.
   - An automatic switch needs a login to bring Desktop up with. It counts as missing when there is no snapshot, when the session cookie's own date has passed, or when Desktop came up at its login page with it the last time. Then the switch waits for the user.
4. **Desktop swap.** baton quits Desktop, saves its login files to the old account's snapshot, restores the target's snapshot, merges Code tab sessions so both accounts see all of them, and relaunches.
   - Quitting can take Desktop well over a minute, so baton waits two. If Desktop quits even later, the next tick finishes the switch and opens it, or only opens it when the switch has been called off by then. One that still runs after 10 minutes is asked again, or, with nothing left to switch, was never closed by baton: it stays closed when you quit it.
   - The merge follows a deletion to the other accounts, with a copy in `backups/`. When most of one account's list is missing without the marks Desktop leaves for deleted chats, nobody deleted that, and the list is put back.
   - Desktop goes on by itself with chats that the 5-hour limit stopped, from a list it keeps per account (`ccd-limit-auto-resume.json`, and for some accounts still a setting in `claude_desktop_config.json`). `sessions.GoOn` moves that list to the new account. With auto-continue it adds the chats that stopped at any other limit in the last 24 hours (`catchup`) and has them all go on at once. It leaves out what the user unticked after that stop and what is open in a terminal, and takes up each stop only once. Desktop checks each chat again before it sends anything. It forgets a chat 6 hours after it should have gone on, so while Desktop stays closed after a switch, baton enters the ones that still count anew every 5 hours.
   - If the restore fails or baton is killed during it, Desktop stays closed until a retry has put a whole login in place: the target's, or the old one when the switch has gone away. If you open Desktop yourself before that, the retry waits like any switch, but not for the out-of-room conditions.
   - Afterwards baton reads in Desktop's log (`~/Library/Logs/Claude/main.log`) whether it came up signed in. If it stands at its login page, the user is told, and automatic switches leave that account out until a new login has been saved.

Quitting waits for a switch that is under way and starts no new one. The LaunchAgent's `ExitTimeOut` gives it a minute for that, the most macOS allows, since launchd would otherwise kill baton after 5 s. An update doesn't reinstall the LaunchAgent, so the daemon adds the key to a file an older baton wrote; launchd reads it at the next login.

Every write goes to a temp file and is renamed into place. The first time baton changes a login it backs up what was there.

### Whose login is it

A saved login must never be overwritten with another account's, so baton checks who Claude Code's Keychain login belongs to before it saves it anywhere. The ids in the login decide. Some Claude Code versions write none; baton then looks for the saved account with the same refresh token, and asks the profile endpoint whose it is when Claude Code has replaced that token. If the answer is an account baton has no login for while `~/.claude.json` names a saved one, it refuses to switch until you log in again. If `~/.claude.json` names a different account, an older Claude Code process wrote its old state back. baton then goes by the Keychain login, puts `~/.claude.json` in step with it, and follows Claude Code to that account. The daemon does this once the mismatch has lasted a tick, `baton switch` right away.

An old login can also come back for the same account, so baton doesn't replace a saved login with one that expires sooner. Expiry times are wrong when the Mac's clock was, and then the login that looks older can be the only one whose refresh token still works. So when Claude Code's login looks older than the saved one, baton keeps both, the second as a spare. The next poll of that account once Claude Code has left it, or a switch back before that, refreshes the saved one, then the spares, and saves the first the server accepts; only then are the spares deleted.

## Chat handoff

Off by default. When it's on, baton decrypts the previous account's saved Desktop cookies in memory, lists its recent chats from claude.ai, and renders the one you pick to Markdown with a short instruction to continue it. The text goes to the clipboard and `~/.baton/handoff/`, where the daemon deletes it after 30 days (`keep`). It never sends anything, and the HTTP client refuses every method but GET.

## Fragile parts

baton depends on undocumented internals of Claude Code and Claude Desktop: the Keychain item name, Desktop's file layout and cookie encryption, the usage endpoint, how Claude Code records a limit and a session's status, Desktop's list of chats that wait for a limit, and a few lines of its log. `baton doctor` checks what can be checked from outside; where the rest changes, baton does less, not something else: a chat stays stopped, a login goes unchecked, a session counts as busy. When a Desktop check fails, Desktop switching pauses entirely, forced switches included, until `baton doctor` passes. When Desktop is newer than the version baton was tested with, automatic Desktop switching goes ahead only while every Desktop check passes outright, warnings included. Code switching keeps working in both cases.
