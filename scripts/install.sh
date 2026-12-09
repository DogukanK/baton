#!/bin/bash
# Installs dist/baton.app into /Applications and runs its "baton install": start at login, link the baton command.
set -euo pipefail
cd "$(dirname "$0")/.."

src=dist/baton.app
dst=/Applications/baton.app
exe=$dst/Contents/MacOS/baton
[[ -d $src ]] || { echo "install: $src not found. Run make sign first." >&2; exit 1; }
codesign --verify --deep --strict "$src" || { echo "install: $src isn't signed. Run make sign first." >&2; exit 1; }

# stop the running daemon before its binary is replaced; baton install starts it again
domain=gui/$(id -u)
if launchctl print "$domain/dev.baton" >/dev/null 2>&1; then
	launchctl bootout "$domain/dev.baton"
	# bootout returns before launchd is done; bootstrapping too early fails
	for _ in {1..25}; do
		launchctl print "$domain/dev.baton" >/dev/null 2>&1 || break
		sleep 0.2
	done
fi

rm -rf "$dst.tmp" "$dst.old"
ditto "$src" "$dst.tmp"
[[ -e $dst ]] && mv "$dst" "$dst.old"
mv "$dst.tmp" "$dst"
rm -rf "$dst.old"
echo "install: copied to $dst"


"$exe" install
