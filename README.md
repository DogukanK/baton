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

- **Auto-switch** at 95% of the 5-hour or 7-day limit, or the moment Claude Code hits it.
- **Claude Code switches in place.** Running sessions can [keep going](#keep-open-sessions-going) on the new account, and one stopped by the limit can [pick up by itself](#auto-continue-optional).
- **Claude Desktop follows** when it's safe, without stealing focus.
- **Sessions follow you** across accounts, in the terminal and in Desktop's Code tab.
- **Menu bar and CLI**, signed and notarized, with one-click or automatic updates.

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

baton checks GitHub for a new release once a day.

- **A new version waits:** an arrow (↑) appears next to baton in the menu bar, and **Update baton to x.y.z** sits at the top of the menu. `baton status` shows it too.
- **Automatic updates** are off by default. Turn them on with **Settings > Install updates automatically** or `baton config autoupdate on`. baton keeps polling and switching while it downloads, and restarts into the new version only when no switch is running. A Desktop switch that is waiting carries on after the restart.
- **If an update fails,** baton stays on the version it has, tells you once, and tries again a day later. The menu item tries right away.
- **After an update,** the first start of the new version tells you so, with a line on what's new.

Every update gets the same checks as a download: signed by baton's Developer ID and notarized by Apple. An update that needs a newer macOS than yours isn't installed.

## Add your accounts

<img src="docs/images/first-run.png" width="330" align="right" alt="baton's menu on first run: Add the account Claude Code is logged in to, Import from claude-swap">

1. Log in to Claude Code (`claude`, then `/login`) and Claude Desktop with your first account.
2. baton menu > **Add the account Claude Code is logged in to**, or `baton add`.
3. Log in to both with your second account and add it the same way.

Used claude-swap before? Pick **Import from claude-swap**, or quit baton from its menu and run `baton import --disable-others`.

macOS asks for Keychain access twice, for **Claude Code-credentials** and **Claude Safe Storage**. Click **Always Allow** on both.

<br clear="right">

## How it works

| | Claude Code | Claude Desktop |
|---|---|---|
| **Switches** | right away, in place | when it's safe: it has to restart |
| **Running work** | sessions pick up the new account within about 30 s, once [Claude Code's question](#keep-open-sessions-going) is off | Code tab sessions are copied to every account |
| **Chats** | `claude --resume` finds every session on any account | Chat history stays per account. Optional handoff copies a chat over |

**When it switches.** Every 3 minutes baton reads each account's 5-hour and 7-day usage, and every minute for the active account once it is at 80%. When the active account reaches the switch point (95% by default), it moves to the account with the most room. Accounts where a single model's weekly limit (like Fable's) is used up come last, but its number alone doesn't make baton leave an account: your other models still work there. If Claude Code hits a limit first, its `StopFailure` hook tells baton at once.

**Before it switches,** at 10 points under the switch point, baton tells you where it will go. **When everything is full,** it tells you once, with the earliest reset time, and again when an account has room. A Claude Code session that stopped at the limit goes on when you send it any message. Turn on [auto-continue](#auto-continue-optional) and it goes on by itself once baton has switched.

<details>
<summary><b>When does Claude Desktop restart?</b></summary>

Only when all of these hold:

- no Code tab session in Desktop is busy or waiting for you,
- Desktop isn't the app in front, or you haven't touched the keyboard or mouse for 60 seconds,
- the account Desktop is on has actually run out and the one it would move to hasn't (only for an automatic switch: when you pick an account, Desktop doesn't wait for this),
- 2 minutes have passed since baton told you the switch is coming.

Until then the menu shows **Desktop switch waiting** and why. **Switch Desktop now** restarts it anyway, **Postpone Desktop switch 30 minutes** holds it back. Desktop reopens in the background, so it never takes focus.
</details>

<details>
<summary><b>Details that keep it from flapping or stalling</b></summary>

- After a switch baton waits at least 5 minutes before switching again.
- Below a real limit it only moves to an account under 85%, so it doesn't bounce between two nearly full accounts. Once the active account is actually out, any account under the switch point will do.
- The usage endpoint often answers HTTP 429. baton then keeps the last reading: usage only grows inside a window, so an account that read 100% stays full until its reset time.
- After a switch Claude Code may warn that thinking blocks from another organization can't be reused. That's harmless. The first message also costs a little more, because the prompt cache starts over.
</details>

<details>
<summary><b>Chat handoff (optional, off by default)</b></summary>

Desktop's Chat tab history lives on Anthropic's servers, per account. Turn on **Settings > Chat handoff (unofficial)** and the menu gets **Continue a chat from**, with the 15 latest chats of the account Desktop was on before. Pick one and baton copies it to the clipboard as a transcript and brings Desktop to the front. Start a new chat and paste. baton never sends anything and never creates a chat. Long chats are cut to about 150,000 characters: the first message and the newest turns. Each transcript is also saved in `~/.baton/handoff/`; baton deletes them after 30 days.
</details>

## Settings

| Setting | Default | Change it |
|---|---|---|
| Switch at | 95% | **Settings > Switch at**: 80, 90, 95, 98 or **Custom**, or `baton config threshold 85` |
| Next account | most room | **Settings > Next account**: the one with the most room, or the next one in order. `baton config strategy order` |
| Account names | the part of the email before the @, or the whole email when two accounts would look the same | account row > **Rename…**, or `baton alias 1 main` |
| Account order | order added | `baton order backup main` puts backup first |
| Auto-switch | on | **Auto-switch** in the menu, or `baton config autoswitch off`. Manual switching always works |
| Chat handoff | off | **Settings > Chat handoff (unofficial)**, or `baton config handoff on` |
| Keep open sessions going | off; baton asks once | **Settings > Keep open sessions going**, or `baton config sessions on`. [What it does](#keep-open-sessions-going) |
| Auto-continue | off | **Settings > Continue after a switch**, or `baton config autocontinue on`. Needs the [`--resume` hook](#auto-continue-optional) |
| Automatic updates | off | **Settings > Install updates automatically**, or `baton config autoupdate on` |
| Account in auto-switch | all | account row > **Disable from auto-switch**, or `baton disable <account>` |

`baton config` shows the current values.

## Commands

| Command | What it does |
|---|---|
| `baton list` | accounts with 5-hour and 7-day usage and reset times |
| `baton status` | which account Code and Desktop are on, any waiting switch or why Desktop switching is paused, and any update |
| `baton switch [n\|email\|alias]` | switch now. With no account it picks the one with the most room. `--now` restarts Desktop right away |
| `baton add` / `remove` / `alias` | manage saved accounts |
| `baton disable` / `enable` | leave an account out of auto-switch |
| `baton config [threshold <20-100> \| strategy best\|order \| autoswitch on\|off \| handoff on\|off \| autocontinue on\|off \| autoupdate on\|off]` | show or change settings |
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

- **The hook** tells baton the moment a turn stops on a usage limit, even one the usage numbers don't show yet. baton switches within a minute. For a session in Desktop's Code tab it is Desktop's account that ran out, so Desktop switches when [it's safe](#how-it-works).
- **The status line** shows the active account and its usage, like `baton: main 5h 42%`. It reads saved data and never touches the network.

Use the full path from `which baton` if Claude Code doesn't find `baton`. `baton doctor` checks the hooks are there.

### Keep open sessions going

Since version 2.1.339 Claude Code stops an open session after a switch with "This session belongs to another account" and waits for your answer. baton can turn that question off, so open sessions go on by themselves. It asks you once, when you have saved a second account. If you say yes, it adds this to `~/.claude/settings.json`:

```json
{ "env": { "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG": "1" } }
```

It applies to sessions started afterwards. Claude Code asks because going on shares the conversation with the account you switched to. If your accounts must not see each other's work, say no. Change your answer with **Settings > Keep open sessions going**, or `baton config sessions on` and `off`; turning it off takes the line out again. If you have set the value yourself, baton doesn't ask. `baton doctor` tells you when the question is on.

### Auto-continue (optional)

Off by default. With it on, a terminal session stopped by a limit goes on by itself once baton has switched, so you don't have to send it a message. It needs [Keep open sessions going](#keep-open-sessions-going) as well. Turn it on with **Settings > Continue after a switch**, or:

```sh
baton config autocontinue on
```

and add a second hook next to `baton hook`:

```json
{ "type": "command", "command": "baton hook --resume", "asyncRewake": true, "timeout": 300 }
```

The `--resume` hook waits in the background, up to 4 minutes, for the switch. When baton has moved Claude Code to an account with room, it gives Claude Code about 35 seconds to pick up the new account, then wakes the stopped session and tells it to continue the task. It wakes a session once per switch, so a second limit right after can't loop, and does nothing when no account has room. Sessions in Desktop's Code tab stay stopped: they are on Desktop's account, which changes only when Desktop restarts. `baton config autocontinue off`, or **Settings > Continue after a switch**, turns it off again; the hook then does nothing.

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

- **`baton doctor`** checks Desktop's login files and cookie format, the Keychain items, the Claude Code login, the usage endpoint, the LaunchAgent and other switchers still running.
- If a Desktop check fails, baton pauses Desktop switching entirely until `baton doctor` passes, and keeps switching Claude Code. The menu says which check failed.
- If Desktop is newer than baton was tested with, baton still switches it automatically, but only while every `baton doctor` Desktop check passes outright; a warning holds the automatic switch. **Switch Desktop now** and `baton switch --now` still work.
- The log is at `~/.baton/baton.log` (**Settings > Open log**). It never contains tokens, cookies, emails or chat text.

## Uninstall

```sh
baton uninstall --purge     # stop at login, delete ~/.baton and baton's Keychain items
rm -rf /Applications/baton.app   # or wherever you put it
```

`baton uninstall` also removes the `baton` command and the Claude Code setting it added. Claude Code and Desktop stay logged in to whichever account was active. Leave out `--purge` to keep your saved accounts.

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

baton is not made by or affiliated with Anthropic. It relies on undocumented parts of Claude Code and Claude Desktop, which an update can change; `baton doctor` is there to catch that before baton touches a login. Using several Claude subscriptions is your responsibility under Anthropic's terms. Security reports: [SECURITY.md](SECURITY.md). License: [MIT](LICENSE).
