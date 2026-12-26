<p align="center">
  <img src="docs/images/icon.png" width="160" alt="baton app icon: an orange relay baton on a blue running track">
</p>

<h1 align="center">baton</h1>

<p align="center">
  <b>Two Claude subscriptions, one Mac.</b><br>
  baton moves Claude Code and Claude Desktop to your other account when one runs out.
</p>

<p align="center">
  <a href="https://github.com/DogukanK/baton/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/DogukanK/baton?label=release&color=2F6BF0"></a>
  <a href="https://github.com/DogukanK/baton/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/DogukanK/baton/actions/workflows/ci.yml/badge.svg"></a>
  <img alt="macOS 13 or later" src="https://img.shields.io/badge/macOS-13%2B-000000?logo=apple">
  <img alt="Apple silicon and Intel" src="https://img.shields.io/badge/Apple%20silicon%20%2B%20Intel-universal-555555">
  <img alt="Notarized by Apple" src="https://img.shields.io/badge/notarized-Developer%20ID-2ea44f">
  <a href="LICENSE"><img alt="MIT license" src="https://img.shields.io/badge/license-MIT-blue"></a>
</p>

<p align="center">
  <a href="https://www.claudeai.directory/launches/baton" target="_blank" rel="noopener"><img src="https://www.claudeai.directory/badge/baton" alt="baton - Listed on Claude AI Directory" width="220" height="54" /></a>
  <a href="https://www.producthunt.com/posts/baton-10?embed=true&utm_source=badge-featured&utm_medium=badge" target="_blank"><img src="https://api.producthunt.com/widgets/embed-image/v1/featured.svg?post_id=1352336&theme=light" alt="baton - Keep coding when one Claude subscription runs out | Product Hunt" width="250" height="54" /></a>
</p>

<p align="center">
  <a href="https://github.com/DogukanK/baton/releases/latest"><b>Download for macOS</b></a>
  &nbsp;·&nbsp; <a href="#install">Install</a>
  &nbsp;·&nbsp; <a href="#how-it-works">How it works</a>
  &nbsp;·&nbsp; <a href="SECURITY.md">Security</a>
</p>

- **Auto-switch** at 95% of the 5-hour or 7-day limit, or the moment Claude Code hits it once you add [its hook](#claude-code-integration).
- **Claude Code switches in place.** Running sessions can [keep going](#keep-open-sessions-going) on the new account, and one stopped by the limit can [pick up by itself](#auto-continue-optional).
- **Claude Desktop follows** when it's safe, without stealing focus, and the Code tab chats the limit stopped [can go on there](#auto-continue-optional) by themselves.
- **Sessions follow you** across accounts, in the terminal and in Desktop's Code tab.
- **Menu bar and CLI**, signed and notarized, with one-click or automatic updates. The app is in English and Turkish, the CLI in English.
- **Set it your way.** Every switch point, wait and notification is [a setting](#settings), in a window and in Terminal, with a default that works.

<p align="center"><img src="docs/images/demo.gif" width="760" alt="Claude Code hits the usage limit on one account; baton switches it to the other account and the session continues after one message"></p>

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/DogukanK/baton/main/install.sh | bash
```

It installs the latest release only if it is signed by baton's developer and notarized by Apple, starts it, and adds the `baton` command. No sudo.

With Homebrew:

```sh
brew trust --cask dogukank/tap/baton    # Homebrew 7 asks you to trust a tap before it loads it
brew install --cask dogukank/tap/baton
```

Or by hand:

1. Download **[baton.dmg](https://github.com/DogukanK/baton/releases/latest/download/baton.dmg)**, the latest release.
2. Drag baton to Applications and open it. It appears in the menu bar, starts at every login, and adds the `baton` command to Terminal.

Needs macOS 13 or later. baton tells you about new versions and installs them from the menu, or by itself if you [turn that on](#updates). It installs only builds signed by its Developer ID and notarized by Apple.

### Updates

baton checks GitHub for a new release once a day, or [as often as you say](#settings). **Settings > Updates** has **Check Now** and shows when the last check was.

- **A new version waits:** an arrow (↑) appears next to baton in the menu bar, and **Update baton to x.y.z** sits at the top of the menu. `baton status` shows it too.
- **Automatic updates** are off by default. Turn them on with **Settings > Updates > Install automatically** or `baton config autoupdate on`. baton keeps polling and switching while it downloads, and restarts into the new version only when no switch is running. A Desktop switch that is waiting carries on after the restart.
- **If an update fails,** baton stays on the version it has, tells you once, and tries again a day later. The menu item tries right away.
- **After an update,** the first start of the new version tells you so, with a line on what's new.

Every update gets the same checks as a download: signed by baton's Developer ID and notarized by Apple. An update that needs a newer macOS than yours isn't installed.

## Add your accounts

<img src="docs/images/first-run.png" width="330" align="right" alt="baton's menu on first run: Add the account Claude Code is logged in to, Import from claude-swap">

1. Log in to Claude Code (`claude`, then `/login`) and Claude Desktop with your first account.
2. baton menu > **Add the account Claude Code is logged in to**, or `baton add`.
3. Log in to both with your second account and add it the same way. From then on **Add** is in **Settings > Accounts**.

Used claude-swap before? Pick **Import from claude-swap**, or quit baton from its menu and run `baton import --disable-others`.

macOS asks for Keychain access to **Claude Code-credentials**: click **Always Allow**. It asks for **Claude Safe Storage** too when you first use chat handoff or `baton doctor`.

<br clear="right">

## How it works

| | Claude Code | Claude Desktop |
|---|---|---|
| **Switches** | right away, in place | when it's safe: it has to restart |
| **Running work** | sessions pick up the new account within about 30 s, once [Claude Code's question](#keep-open-sessions-going) is off | Code tab sessions are copied to every account |
| **Chats** | `claude --resume` finds every session on any account | Chat history stays per account. Optional handoff copies a chat over |

The switch points and waits below are the defaults. [You can change them](#settings).

**When it switches.** Every 3 minutes baton reads each account's 5-hour and 7-day usage. When the active account reaches the switch point (95% by default), it moves to the account with the most room. If Claude Code hits a limit first, its [`StopFailure` hook](#claude-code-integration) tells baton at once which limit that was and when it resets. Accounts where a single model's weekly limit (like Fable's) is used up come last. Its number alone doesn't make baton leave an account, since your other models still work there. When a session stops at it, baton moves to an account that has room for that model, if there is one.

**When it stays.** Claude waits at a limit and goes on by itself after the reset, and a switch would end that wait. So baton doesn't leave an account that has room again within 15 minutes. It tells you when that is. With [auto-continue](#auto-continue-optional) set up it switches anyway when it can wake the stopped sessions itself.

**To undo a switch,** click **Switch Back** in the notice about it. baton then leaves that account only once it is used up. The notice has no such button when the account is used up already. **Settings > Accounts > Recent switches** lists the last ones and why each happened.

**Before it switches,** at 10 points under the switch point, baton tells you where it will go. **When everything is full,** it tells you once, with the earliest reset time, and again when an account has room. After a switch, a Claude Code session that had stopped at the limit goes on when you send it any message, or by itself with [auto-continue](#auto-continue-optional).

<details>
<summary><b>When does Claude Desktop restart?</b></summary>

Only when all of these hold:

- no Code tab session in Desktop is busy,
- Desktop isn't the app in front, or you haven't touched the keyboard or mouse for 60 seconds,
- the account Desktop is on has run out and the one it would move to hasn't (only for an automatic switch: when you pick an account, Desktop doesn't wait for this),
- 2 minutes have passed since baton told you the switch is coming. If a chat is waiting for your answer it is 10 minutes, and baton says so, because its question may not survive the restart.

From the switch point on it doesn't wait until the account is full, if nobody would notice the restart: no keyboard or mouse for 5 minutes, no chat that worked or asked you something in that time, and no command running in the background or in one of Desktop's terminals. If you come back before the restart, the next break has to be twice as long, so you aren't told in every short one.

Desktop goes by the account it is on, also when Claude Code is on another one. An automatic switch doesn't take it to an account baton has no working Desktop login for: Desktop would open at its login page. baton tells you instead. Pick **Switch Desktop now** and sign in there once.

The notice has two buttons, **Switch Now** and **Wait 30 Minutes**. Until the switch the menu shows **Desktop switch waiting** and why, with the same two choices. Desktop reopens in the background, so it never takes focus. If you quit Desktop yourself, nothing has to restart and baton changes its account then.

A restart ends the commands running in Desktop (the notice counts them) and an open incognito chat, which can't be brought back.

Would you rather decide yourself? With **Settings > Claude Desktop > Ask me before restarting it** nothing restarts until you click **Switch Now**. With **Leave it alone** baton only switches Claude Code, and Desktop moves only when you ask for it by name: `baton switch <account> --now`.
</details>

<details>
<summary><b>Details that keep it from flapping or stalling</b></summary>

- After a switch baton waits at least 5 minutes before switching again.
- Below a real limit it only moves to an account under 85%, so it doesn't bounce between two nearly full accounts. Once the active account is actually out, any account under the switch point will do. If you set that lower and every account is over it, one under 95% will do.
- The usage endpoint answers about 28 requests an hour for an account, then refuses for about an hour. baton asks 20 times, and when it is refused it waits as long as it's told. Until then the last reading counts: usage only grows inside a window, so an account that read 100% stays full until its reset time.
- After a switch Claude Code may warn that thinking blocks from another organization can't be reused. It goes on without them. The first message also costs more than usual, because the prompt cache starts over and the whole conversation is read again: in a long session that takes a visible bite out of the new account's 5-hour limit.
</details>

<details>
<summary><b>Chat handoff (optional, off by default)</b></summary>

Desktop's Chat tab history lives on Anthropic's servers, per account. Turn on **Settings > Chats and sessions > Chat handoff (unofficial)** and the menu gets **Continue a chat from**, with the 15 latest chats of the account Desktop was on before. Pick one and baton copies it to the clipboard as a transcript and brings Desktop to the front. Start a new chat and paste. baton never sends anything and never creates a chat. Long chats are cut to about 150,000 characters: the first message and the newest turns. Each transcript is also saved in `~/.baton/handoff/`; baton deletes them after 30 days, or [when you say](#settings).
</details>

## Settings

The defaults suit most people. Everything can be changed, in baton menu > **Settings…** or in Terminal:

```sh
baton config                      # every setting, its value and what it does
baton config threshold 85         # change one
baton config threshold default    # put it back
baton config reset                # put them all back
```

<p align="center"><img src="docs/images/settings.png" width="760" alt="baton's Settings window on the General tab: auto-switch, the switch points, the next account, the menu bar, the language and a shortcut"></p>

The window says below each setting what it does, and a change counts right away. Where it offers a few numbers or times, **Custom…** takes any other. What few people need is folded away under **Advanced**. A setting that does nothing with the others as they are is grey and says why.

To open the window without the menu, open baton again from Applications.

| In the window | `baton config` | Default |
|---|---|---|
| **Auto-switch**, also in the menu itself. With it off nothing is switched by itself, not even a Desktop that was waiting for it. Switching by hand always works | `autoswitch` | on |
| **Switch at**: how full an account gets first | `threshold` | 95% |
| **Weekly limit**: the 7-day limit's own switch point. `same` follows **Switch at** | `weekly` | same |
| **Next account**: `best` is the one with the most room, `order` the next one in [your order](#accounts) | `strategy` | best |
| **Menu bar**: the active account and its 5-hour usage, the weekly usage too (`both`), no name (`usage`), or only the `icon` | `menubar` | account |
| **Language** of the menu, the window and notifications: like macOS (`auto`), English (`en`) or Turkish (`tr`). Commands in Terminal are in English | `language` | auto |
| **Shortcut for Switch to best**: keys that do it in any app, like `ctrl+opt+b`: a letter or a digit with at least two of ctrl, opt, shift and cmd | `shortcut` | off |

<details>
<summary><b>General > Advanced</b></summary>

| In the window | `baton config` | Default |
|---|---|---|
| **Room the next account needs**: how many points below the switch point it has to be, up to half of it, so baton doesn't bounce between two nearly full accounts | `margin` | 10 |
| **Pause between switches**. An account that is used up is left after 5 minutes at the latest | `cooldown` | 5m |
| **Stay if there is room again within**: Claude waits at a limit and goes on after the reset, and a switch would end that wait. With auto-continue set up, Claude Code switches anyway | `stay` | 15m |
| **Look whether to switch every**. Longer than 3 minutes would be too late for [auto-continue](#auto-continue-optional) in a terminal | `poll` | 1m |
| **Read each account's usage every**. With a longer time baton notices later. 3 minutes is the least: asked more often, the usage endpoint stops answering for an hour | `refresh` | 3m |
</details>

<details>
<summary><b>Claude Desktop</b></summary>

| In the window | `baton config` | Default |
|---|---|---|
| **Switch it when it's safe** (`auto`), **Ask me before restarting it** (`ask`) or **Leave it alone** (`off`) | `desktop` | auto |
| **Tell me before it restarts**: how long before | `notice` | 2m |
| **If a chat waits for your answer**: the same, while a restart would lose its question | `chatnotice` | 10m |
| **Postpone for**: how long Postpone holds a restart back | `postpone` | 30m |
| **Switch early when quiet for**: after this long with nothing going on, Desktop leaves an account that is only nearly full | `quiet` | 5m |
| **You're away after**: while Desktop is in front, it restarts only this long after your last key or click | `away` | 1m |
</details>

<details>
<summary><b>Notifications</b></summary>

| In the window | `baton config` | Default |
|---|---|---|
| **Tell me about every step** (`all`), or **Only what needs me or went wrong** (`important`) | `notifications` | all |
| **Warn before the switch point**: how many points before, up to half of it | `warn` | 10 |
</details>

<details>
<summary><b>Chats and sessions</b></summary>

| In the window | `baton config` | Default |
|---|---|---|
| **Keep open sessions going**. [What it does](#keep-open-sessions-going) | `sessions` | off; baton asks once |
| **Continue after a switch**. Terminal sessions also need a [second hook](#auto-continue-optional) | `autocontinue` | off |
| **Continue chats stopped within**: how long ago a limit may have stopped a Code tab chat for it to go on | `catchup` | 1d |
| **Chat handoff (unofficial)**. [What it does](#how-it-works) | `handoff` | off |
| **Keep copies for**: how long baton keeps what it puts aside in `~/.baton` | `keep` | 30d |
</details>

<details>
<summary><b>Updates</b></summary>

| In the window | `baton config` | Default |
|---|---|---|
| **Check every**: how often baton looks for a new version, or `off` | `updatecheck` | 1d |
| **Install automatically** | `autoupdate` | off |
</details>

Times are written like `90s`, `5m` or `1h30m`, and most waits can be `off`.

The settings are saved in `~/.baton/settings.json`, except for auto-switch and **Keep open sessions going**, which is a setting of Claude Code's own. You can edit the file by hand. If baton can't read a value, it does nothing by itself until that is fixed, and says so in the menu. A name it doesn't know has no effect and stays in the file, and baton tells you.

### Accounts

<img src="docs/images/menu.png" width="300" align="right" alt="baton's menu: three accounts with their 5-hour and 7-day usage, Switch to best, Auto-switch, Settings and Quit">

A click on an account in the menu switches to it. From 80% on its row says when that limit resets. **Settings > Accounts** has each account with an **Edit** menu:

| | In Terminal |
|---|---|
| **Rename…**: without a name of its own an account is called by the part of its email before the @, or the whole email when two would look the same | `baton alias 1 main` |
| **Move Up** and **Move Down**: the order of the accounts, which **Next account** can go by | `baton order backup main` puts backup first |
| **Leave Out of Auto-Switch** | `baton disable <account>` |
| **Sign In Again**, when baton says an account needs it. A click on the account in the menu does the same. Terminal opens Claude Code's own sign-in. The account in use stays as it is meanwhile | `baton login <account>` |
| **Remove…**: not while Claude Code or Desktop is on it | `baton remove <account>` |

<br clear="right">

## Commands

| Command | What it does |
|---|---|
| `baton list` | accounts with 5-hour and 7-day usage and reset times |
| `baton status` | which account Code and Desktop are on, any waiting switch or why Desktop switching is paused, and any update |
| `baton switch [n\|email\|alias]` | switch now. With no account it picks the one with the most room. `--now` restarts Desktop right away. Typed in Desktop's Code tab, the baton in the menu bar does the restart, since it would end this command too |
| `baton add` / `remove` / `alias` | manage saved accounts |
| `baton login <account>` | sign in to a saved account again; the one in use stays |
| `baton disable` / `enable` | leave an account out of auto-switch |
| `baton config [<setting> [<value>]]` | show every setting, or show or change one. `baton config reset` puts them all back |
| `baton order <account>...` | renumber accounts, the ones named first |
| `baton doctor` | check everything baton relies on |
| `baton import [--disable-others]` | bring in accounts from claude-swap (quit baton from its menu first) |
| `baton statusline` / `baton hook [--resume]` | for Claude Code's status line and `StopFailure` hook, see below |
| `baton install` / `uninstall [--purge]` | start at login, or stop |

`list`, `status`, `config`, `switch` and `order` take `--json`.

## Claude Code integration

Add to `~/.claude/settings.json`:

```json
{
  "hooks": {
    "StopFailure": [
      { "matcher": "rate_limit", "hooks": [
        { "type": "command", "command": "baton hook" }
      ]}
    ]
  },
  "statusLine": { "type": "command", "command": "baton statusline" }
}
```

- **The hook** tells baton the moment a turn stops on a usage limit, even one the usage numbers don't show yet: which limit it was and when it resets, as Claude Code recorded it. baton switches within a minute. For a session in Desktop's Code tab it is Desktop's account that ran out, so Desktop switches when [it's safe](#how-it-works).
- **The status line** shows the active account and its usage, like `baton: main 5h 42%`. It reads saved data and never touches the network.

Use the full path from `which baton` if Claude Code doesn't find `baton`. `baton doctor` checks the hooks are there.

### Keep open sessions going

Since version 2.1.339 Claude Code stops an open session after a switch with "This session belongs to another account" and waits for your answer. baton can turn that question off, so open sessions go on by themselves. It asks you once, when you have saved a second account. If you say yes, it adds this to `~/.claude/settings.json`:

```json
{ "env": { "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG": "1" } }
```

It applies to sessions started afterwards. Claude Code asks because going on shares the conversation with the account you switched to. If your accounts must not see each other's work, say no. Change your answer with **Settings > Chats and sessions > Keep open sessions going**, or `baton config sessions on` and `off`; turning it off takes the line out again. If you have set the value yourself, baton doesn't ask. `baton doctor` tells you when the question is on.

### Auto-continue (optional)

Off by default. With it on, work that a limit stopped goes on by itself once baton has switched, so you don't have to send it a message. Turn it on with **Settings > Chats and sessions > Continue after a switch**, or:

```sh
baton config autocontinue on
```

**Desktop's Code tab** needs nothing else. Desktop keeps a list of chats that wait for a limit to reset, one per account. While Desktop is quit for a switch, baton moves that list to the new account and adds the chats of the last 24 hours that stopped at a weekly or a single model's limit, which Desktop never lists itself. About a minute and a half after Desktop opens it goes on with them, one after another, and shows a countdown that you can stop. It leaves out chats that are finished, archived, answered or unticked, and those you have open in a terminal.

**Terminal sessions** need [Keep open sessions going](#keep-open-sessions-going) as well, and a second hook next to `baton hook`:

```json
{ "type": "command", "command": "baton hook --resume", "asyncRewake": true, "timeout": 300 }
```

The `--resume` hook waits in the background, up to 4 minutes, for the switch. When baton has moved Claude Code to an account with room, it gives Claude Code about 35 seconds to pick up the new account, then wakes the stopped session and tells it to continue the task. It wakes a session once per switch, so a second limit right after can't loop, and does nothing when no account has room. If the switch comes only after those 4 minutes, send the session a message: baton's notification says which it is. At a limit that resets more than a day later Claude Code opens a menu; the session goes on once you press Enter there.

Without auto-continue baton still moves Desktop's own list, so the chats on it go on when the old account's limit would have reset. A message you typed while a chat was stopped stays with the account you typed it on. `baton config autocontinue off`, or **Settings > Chats and sessions > Continue after a switch**, turns it off again; the hook then does nothing.

<details>
<summary><b>Run your own script on a switch</b></summary>

If they exist and are executable, baton runs `~/.baton/hooks/pre-switch` before a Claude Code switch and `~/.baton/hooks/post-switch` after it. Both get `BATON_FROM` and `BATON_TO` (account ids, not emails) and `BATON_KIND=code`, and 10 seconds to finish. A non-zero exit from `pre-switch` cancels the switch. Output goes to `~/.baton/baton.log`.

```sh
#!/bin/sh
# ~/.baton/hooks/post-switch
osascript -e "display notification \"now on $BATON_TO\" with title \"baton\""
```
</details>

## Troubleshooting

- **`baton doctor`** (or **Settings > Troubleshooting > Run Doctor**, which shows what didn't pass) checks baton's settings, Desktop's login files and cookie format, the Keychain items, the Claude Code login and its open sessions, the usage endpoint, the LaunchAgent and other switchers still running.
- If a Desktop check fails, baton pauses Desktop switching entirely until `baton doctor` passes, and keeps switching Claude Code. The menu says which check failed.
- If Desktop is newer than baton was tested with, baton still switches it automatically, but only while every `baton doctor` Desktop check passes outright; a warning holds the automatic switch. **Switch Desktop now** and `baton switch --now` still work.
- The log is at `~/.baton/baton.log` (**Settings > Troubleshooting > Open Log**). It never contains tokens, cookies, emails or chat text.

## Uninstall

```sh
baton uninstall --purge     # stop at login, delete ~/.baton and baton's Keychain items
rm -rf /Applications/baton.app   # or wherever you put it
```

`baton uninstall` also removes the `baton` command and the Claude Code setting it added. The status line and the hooks you added to `~/.claude/settings.json` are yours to take out. Claude Code and Desktop stay logged in to whichever account was active. Leave out `--purge` to keep your saved accounts.

<a name="build-from-source"></a>
<details>
<summary><b>Build from source</b></summary>

You need Go 1.27 and Xcode.

```sh
git clone https://github.com/DogukanK/baton.git && cd baton
make sign      # dist/baton.app, universal, signed with the identity in your Keychain
make install   # copy to /Applications, link the baton command, start at login
```

Any Apple Development certificate works for your own Mac; pick one with `BATON_SIGN_ID="Apple Development: ..."`, or `BATON_SIGN_ID=- make sign` for ad hoc. A build made at a release tag updates itself like a download; other builds don't. See [CONTRIBUTING.md](CONTRIBUTING.md) for tests and releases, and [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how the code fits together.
</details>

## Also by me

**[Wrapped for Claude](https://wrapped.kurnaz.dev/?utm_source=baton)**: your Claude Code year as a tap-through story. Busiest hour, longest streak, top tools and a persona, read from the logs on your own Mac. One command, nothing uploaded:

```
npx wrapped-for-claude
```

Or [watch a sample](https://wrapped.kurnaz.dev/?demo&utm_source=baton) without installing anything.

## Unofficial

baton is not made by or affiliated with Anthropic. It relies on undocumented parts of Claude Code and Claude Desktop, which an update can change. `baton doctor` checks them, and baton does the same for Desktop before every Desktop switch. Using several Claude subscriptions is your responsibility under Anthropic's terms. Security reports: [SECURITY.md](SECURITY.md). License: [MIT](LICENSE).
