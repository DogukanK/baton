# Security policy

baton handles Claude logins: OAuth tokens, Desktop session cookies, and the Keychain items that hold them. A bug here can leak a login or sign you out, so security reports are welcome and taken seriously.

## Reporting a vulnerability

Please report privately. Don't open a public issue.

Use GitHub's private reporting: the **Security** tab of this repository, then **Report a vulnerability**. If you can't use GitHub, email the `security` mailbox at the domain `kurnaz.dev` (written this way to keep it away from spam bots). Include:

- what an attacker can do, and what they need first (local user, another app, network position)
- steps to reproduce, or a proof of concept
- the baton version (`baton version`) and macOS version

You'll get an answer within 7 days. Once a fix ships, the advisory is published with credit to you unless you'd rather stay anonymous.

## Verifying a download

Every release is built, signed and notarized by the Release workflow in this repository. To check a file you downloaded:

```sh
shasum -a 256 -c --ignore-missing SHA256SUMS                 # matches the release's checksums
gh attestation verify baton-X.Y.Z.dmg --repo DogukanK/baton   # was built by this repository's workflow
spctl -a -vv /Applications/baton.app                          # notarized Developer ID, team HTT6RU8WU4
```

## Supported versions

Only the latest release gets security fixes. The app tells you about a new one and installs it with one click, or by itself if you turn that on.

## What baton touches

What's in scope, so you know where to look:

| Data | Where it lives | Who can read it |
|---|---|---|
| Claude Code OAuth tokens, one per saved account, and a second one while baton can't tell which still works | login Keychain, service `baton` | your user, through `/usr/bin/security` |
| Claude Desktop login snapshots (cookies, local storage) | `~/.baton/desktop/<account>/`, mode 0700 | your user |
| Backup of the Claude Code login taken on the first `baton add` | login Keychain, service `baton`, item `backup:<time>` | your user, through `/usr/bin/security` |
| Backups of Claude Desktop's login (cookies, local storage): one on the first `baton add`, and one before baton replaces a Desktop login it has no snapshot of | `~/.baton/backups/<time>/desktop/` and `~/.baton/backups/<time>-unsaved-<account>/`. Unsaved ones are deleted after 30 days, or after what you set as `keep` | your user |
| Code tab entries of chats that you deleted on one account and baton removed from the others (title, folder, session id; not the conversation) | `~/.baton/backups/<time>-chats/`, deleted after 30 days, or `keep` | your user |
| Your accounts with their emails, usage readings, settings, state, and the last 20 switches with account ids | `~/.baton/*.json` | your user |
| Chat handoff text | `~/.baton/handoff/<chat>.md`, mode 0600, deleted after 30 days, or `keep`, and the clipboard | your user and any app that reads the clipboard |
| Log | `~/.baton/baton.log` | your user. It holds ids and error texts, never tokens, cookies, emails or chat text |

A switch puts a saved login where the app keeps its own. For Claude Code that is the Keychain item `Claude Code-credentials` and the account in `~/.claude.json`. For Desktop it is the login in `config.json`, and `Cookies`, `Local Storage`, `Session Storage`, `IndexedDB` and `WebStorage`, in Desktop's folder.

Files of the Claude apps that baton changes besides the logins: the Code tab's session entries in `claude-code-sessions/`, copied between your accounts, and Desktop's list of chats that go on after a limit, in `ccd-limit-auto-resume.json` and `claude_desktop_config.json`. It writes them only while Desktop is quit. It reads the last lines of session transcripts to see which limit stopped them, and Desktop's log to see whether a switch left it signed in. Of these it keeps the limit, its reset time and whether Desktop is signed in, never what a chat says. If you let it keep open sessions going, it sets `CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG` in `~/.claude/settings.json`.

`baton login`, also behind **Sign In Again**, runs Claude Code's own `claude auth login`, which opens your browser. baton sees neither your password nor the code, only the login Claude Code saves at the end. Claude Code runs with an empty config folder of its own for that, so the login in use isn't touched, except when it is the same account's: Claude Code then gets the new one. baton moves the new login to its own Keychain item and deletes that folder and the Keychain item Claude Code made for it.

To start at login it adds `~/Library/LaunchAgents/dev.baton.plist`, and for the `baton` command a link in `/usr/local/bin`, `/opt/homebrew/bin` or `~/.local/bin`.

`baton uninstall` takes out the setting, the LaunchAgent and the link. With `--purge` it also deletes `~/.baton`, the saved logins and the `backup:<time>` items in the Keychain.

Network access:

- `api.anthropic.com` and `platform.claude.com`, with each account's own OAuth token, to read usage, to ask whose a login is, and to refresh tokens. Redirects are never followed.
- `claude.ai`, GET only and only with chat handoff turned on, to read your own chats with Desktop's saved cookies. A transport-level guard refuses any other HTTP method.
- `api.github.com`, `github.com`, and the `githubusercontent.com` hosts GitHub serves release files from, GET only, to check for and download updates. `baton config updatecheck off` leaves the checks to you. A download is installed only if it is signed with baton's Developer ID and notarized by Apple: `codesign --verify --deep --strict` passes, the team is baton's, and `spctl` accepts it as a notarized Developer ID app. The app's own version must also match the release tag and be newer than the running baton, so an old build can't be passed off as a new release. Otherwise it is deleted and the installed app stays.

## Out of scope

- Anything that requires an attacker who already runs code as your user. That user can read your Keychain and files anyway.
- Anthropic's own services, Claude Code or Claude Desktop. Report those to Anthropic.
- baton breaking after a Claude update. That's a bug, not a vulnerability; open a normal issue.
