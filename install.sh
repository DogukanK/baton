#!/bin/bash
# Installs the latest baton release:
#
#   curl -fsSL https://raw.githubusercontent.com/DogukanK/baton/main/install.sh | bash
#
# It downloads baton-X.Y.Z.zip from GitHub Releases, installs it only if it is signed by baton's Developer ID team
# and notarized by Apple, puts baton.app in /Applications (or ~/Applications), then runs "baton install": start at
# login and add the baton command. No sudo. BATON_ZIP=<path> installs a zip you already have instead.
set -euo pipefail

say() { printf '\033[1mbaton:\033[0m %s\n' "$*"; }
fail() { printf '\033[1mbaton:\033[0m %s\n' "$*" >&2; exit 1; }

# check_zip refuses a zip that could write outside baton.app: every entry under baton.app/, no "..", no symlinks
check_zip() {
	local names e
	names=$(zipinfo -1 "$1" 2>/dev/null) || fail "the download isn't a zip file. Nothing was installed."
	while IFS= read -r e; do
		[[ $e == baton.app/* && /$e/ != */../* ]] || fail "the download has an unexpected file in it. Nothing was installed."
	done <<<"$names"
	if zipinfo "$1" | grep '^l' >/dev/null; then # not grep -q: an early exit would fail the pipe under pipefail
		fail "the download has a symlink in it. Nothing was installed."
	fi
}

# wait_stopped waits until launchd has ended the baton it was told to stop. launchd gives it two minutes (ExitTimeOut in
# its LaunchAgent) to finish a switch between accounts.
wait_stopped() {
	for _ in {1..625}; do
		launchctl print "$domain/dev.baton" >/dev/null 2>&1 || return 0
		sleep 0.2
	done
}

# cleanup runs on every exit. If the install stopped halfway, it puts the old app back and starts the baton that was
# running again, so a failed upgrade leaves things as they were.
cleanup() {
	[[ -z ${tmp:-} ]] || rm -rf "$tmp"
	[[ -n ${installing:-} ]] || return 0
	if [[ ! -e $dest/baton.app && -e $dest/baton.app.old ]]; then
		mv "$dest/baton.app.old" "$dest/baton.app" || true
	fi
	rm -rf "$dest/baton.app.tmp" || true
	[[ -n ${stopped:-} ]] || return 0
	wait_stopped
	for _ in {1..10}; do # launchd may still be ending the copy just stopped
		if launchctl bootstrap "$domain" "$HOME/Library/LaunchAgents/dev.baton.plist" >/dev/null 2>&1; then
			say "The install didn't finish. baton was started again." >&2
			return 0
		fi
		sleep 0.5
	done
	say "The install didn't finish and baton isn't running. Open baton.app in $dest to start it." >&2
}

# everything runs from main, so a download cut off halfway executes nothing
main() {
	local repo=DogukanK/baton team=HTT6RU8WU4 tag=""
	[[ $(uname -s) == Darwin ]] || fail "baton runs on macOS only."
	(($(sw_vers -productVersion | cut -d. -f1) >= 13)) || fail "baton needs macOS 13 or later."

	tmp=$(mktemp -d) # global, like dest, domain, installing and stopped: the EXIT trap runs after main returns
	installing="" stopped=""
	trap cleanup EXIT
	if [[ -n ${BATON_ZIP:-} ]]; then
		cp "$BATON_ZIP" "$tmp/baton.zip"
	else
		tag=$(curl -fsSL --proto '=https' "https://api.github.com/repos/$repo/releases/latest" |
			sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1) || true
		[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "couldn't find the latest release on GitHub."
		say "Downloading baton ${tag#v}…"
		curl -fsSL --proto '=https' -o "$tmp/baton.zip" \
			"https://github.com/$repo/releases/download/$tag/baton-${tag#v}.zip"
	fi

	check_zip "$tmp/baton.zip"
	ditto -x -k "$tmp/baton.zip" "$tmp/x"
	local app=$tmp/x/baton.app
	[[ -d $app ]] || fail "the download has no baton.app. Nothing was installed."
	# the same checks baton's own updater makes
	local req='identifier "dev.baton.app" and anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "'$team'"'
	codesign --verify --deep --strict -R="$req" "$app" 2>/dev/null ||
		fail "the download isn't signed by baton's developer. Nothing was installed."
	# spctl's exit status is the verdict; the source line says why it accepted
	local assess
	assess=$(spctl -a -t exec -vv "$app" 2>&1) ||
		fail "macOS didn't accept the download as notarized. Nothing was installed."
	[[ $assess == *': accepted'* && $assess == *'source=Notarized Developer ID'* ]] ||
		fail "macOS didn't accept the download as notarized. Nothing was installed."
	# an old signed build republished under a new tag would pass the checks above
	if [[ -n $tag ]]; then
		local v
		v=$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist" 2>/dev/null) || true
		[[ $v == "${tag#v}" ]] || fail "the download is version ${v:-unknown}, not ${tag#v}. Nothing was installed."
	fi

	dest=/Applications
	if [[ ! -w $dest ]]; then
		dest=$HOME/Applications
		mkdir -p "$dest"
	fi
	# everything that can easily fail comes before a running baton is stopped
	installing=1
	rm -rf "$dest/baton.app.tmp" "$dest/baton.app.old" ||
		fail "couldn't delete an old copy in $dest. Delete baton.app.old there, then run this again. Nothing was installed."
	ditto "$app" "$dest/baton.app.tmp" || fail "couldn't copy baton to $dest. Nothing was installed."
	# a running baton is stopped before its app is replaced; the new one's install starts it again
	domain=gui/$(id -u)
	if launchctl print "$domain/dev.baton" >/dev/null 2>&1; then
		stopped=1
		say "Stopping the running baton. If it is switching accounts, it finishes that first."
		launchctl bootout "$domain/dev.baton" >/dev/null 2>&1 || true # it also fails when baton takes a while to end
		wait_stopped
	fi
	[[ -e $dest/baton.app ]] && mv "$dest/baton.app" "$dest/baton.app.old"
	mv "$dest/baton.app.tmp" "$dest/baton.app"
	rm -rf "$dest/baton.app.old" || say "Couldn't delete the old version. You can delete $dest/baton.app.old yourself."
	say "Installed $("$dest/baton.app/Contents/MacOS/baton" version) in $dest."

	"$dest/baton.app/Contents/MacOS/baton" install
	installing=""
	say "Next: log in to Claude Code with each account and pick \"Add the account Claude Code is logged in to\" in the baton menu, or run baton add."
}

main "$@"
