# Contributing

Thanks for helping. Please follow the [code of conduct](CODE_OF_CONDUCT.md). baton is small on purpose, so the bar for new features is high and the bar for fixes is low.

## The most useful thing you can send

A report that a Claude Code or Claude Desktop update broke baton. Open an issue with:

- `baton version`, your macOS version, and the Claude Desktop version (About Claude)
- the output of `baton doctor`, with emails removed
- the last lines of `~/.baton/baton.log` around the failure

## Build and test

You need macOS, Go (the version in `go.mod`) and the Xcode command line tools, because the menu bar and notifications use cgo.

```sh
make build      # bin/baton, CLI only
make test       # go test ./...
make app        # dist/baton.app, unsigned
```

`make sign` signs with the hardened runtime, using the one signing identity in your Keychain. An Apple Development certificate is enough to run your build on your Mac; with none, `BATON_SIGN_ID=- make sign` signs it ad hoc.

To try your build without disturbing an installed baton, run the CLI from `bin/baton`. To run the menu bar app, quit the installed one first (menu > Quit baton), then `bin/baton daemon`.

## Rules for changes

- **Tests never touch real data.** No real Keychain, no real `~/.baton`, no real `~/.claude.json`, no real `~/Library/Application Support/Claude`, no network. Use the fakes the existing tests use (`keychain.NewFake`, `app.NewForTest`, temp dirs, `httptest`).
- **Nothing sensitive in logs or errors.** Ids and error texts only. Never tokens, cookie values, emails or chat text.
- **claude.ai stays read-only.** The chats client refuses any method but GET, and that guard stays.
- **Keep the shape.** Decisions are pure functions in `internal/engine`, persistence is in `internal/state`, and `internal/app` wires them. See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).
- **A setting is one row.** Add it to `state.AllSettings` with a default that suits people who never open Settings; the Settings window, `baton config` and `settings.json` are made from it. A time or a number that a user could reasonably want otherwise belongs there, not in a constant.
- **New logic comes with a test.** `go vet ./...` and `go test ./...` must pass. CI runs both.
- **Plain copy.** Menu items and notifications are short and say what happens. Each also needs its Turkish in `internal/l10n/tr.go`; tests name the ones that are missing. If you don't know Turkish, say so in the pull request and leave it to the maintainer.

## Pull requests

One change per PR, with a description of what it fixes and how you checked it. If you change how baton touches a login (Keychain, Desktop files, locks), say how you tested it against a real Claude install, since CI can't.

## Security issues

Don't open an issue. See [SECURITY.md](SECURITY.md).

## Releases

The maintainer cuts releases by pushing a `vX.Y.Z` tag; `.github/workflows/release.yml` runs the tests, then builds, signs, notarizes and publishes them. A failing test stops the release. The first entry of the release notes becomes the "what's new" line in baton's update notice, so merge the most notable pull request first or put a summary line at the top of the notes.

After a release:

- Homebrew: set `version` and `sha256` (of `baton-X.Y.Z.dmg`, from `SHA256SUMS`) in `Casks/baton.rb` of [DogukanK/homebrew-tap](https://github.com/DogukanK/homebrew-tap).
- Website: set `softwareVersion` in `public/index.html` of baton-site.
