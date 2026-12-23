#!/bin/bash
# Installs dist/baton.app into /Applications and runs its "baton install": start at login, link the baton command.
set -euo pipefail
cd "$(dirname "$0")/.."

src=dist/baton.app
dst=/Applications/baton.app
exe=$dst/Contents/MacOS/baton
[[ -d $src ]] || { echo "install: $src not found. Run make sign first." >&2; exit 1; }
codesign --verify --deep --strict "$src" || { echo "install: $src isn't signed. Run make sign first." >&2; exit 1; }

domain=gui/$(id -u)
stopped="" done=""
# bootout returns before launchd is done, and bootstrapping too early fails. launchd gives baton two minutes
# (ExitTimeOut in packaging/dev.baton.plist.tmpl) to finish a switch between accounts.
wait_stopped() {
	for _ in {1..625}; do
		launchctl print "$domain/dev.baton" >/dev/null 2>&1 || return 0
		sleep 0.2
	done
}
# if the install stops halfway, put the old app back and start the baton that was running again
cleanup() {
	[[ -z $done ]] || return 0
	[[ -e $dst || ! -e $dst.old ]] || mv "$dst.old" "$dst" || true
	rm -rf "$dst.tmp" || true
	[[ -n $stopped ]] || return 0
	wait_stopped
	for _ in {1..10}; do # launchd may still be ending the copy just stopped
		launchctl bootstrap "$domain" "$HOME/Library/LaunchAgents/dev.baton.plist" >/dev/null 2>&1 && break
		sleep 0.5
	done
}
trap cleanup EXIT

rm -rf "$dst.tmp" "$dst.old"
ditto "$src" "$dst.tmp"

# stop the running daemon before its binary is replaced; baton install starts it again
if launchctl print "$domain/dev.baton" >/dev/null 2>&1; then
	stopped=1
	launchctl bootout "$domain/dev.baton" || true # it also fails when baton takes a while to end
	wait_stopped
fi

[[ -e $dst ]] && mv "$dst" "$dst.old"
mv "$dst.tmp" "$dst"
rm -rf "$dst.old" || echo "install: couldn't delete $dst.old" >&2
echo "install: copied to $dst"

"$exe" install
done=1
