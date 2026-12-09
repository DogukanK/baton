#!/bin/bash
# Signs dist/baton.app with the hardened runtime. Identity: $BATON_SIGN_ID, else the Developer ID
# Application identity, else the only codesigning identity in the Keychain.
set -euo pipefail
cd "$(dirname "$0")/.."

app=dist/baton.app
[[ -d $app ]] || { echo "sign: $app not found. Run make app first." >&2; exit 1; }

id=${BATON_SIGN_ID:-}
if [[ -z $id ]]; then
	ids=$(security find-identity -v -p codesigning | grep -E '^ +[0-9]+\) ' || true)
	devid=$(printf '%s' "$ids" | grep -F '"Developer ID Application:' || true)
	[[ $(printf '%s' "$devid" | grep -c .) -eq 1 ]] && ids=$devid
	n=$(printf '%s' "$ids" | grep -c . || true)
	if [[ $n -ne 1 ]]; then
		echo "sign: found $n codesigning identities. Set BATON_SIGN_ID to one of them:" >&2
		[[ -n $ids ]] && printf '%s\n' "$ids" | sed -E 's/^ +[0-9]+\) [0-9A-F]+ /  /' >&2
		exit 1
	fi
	id=$(printf '%s' "$ids" | sed -E 's/^ +[0-9]+\) ([0-9A-F]+) .*/\1/')
	name=$(printf '%s' "$ids" | sed -E 's/^[^"]*"(.*)"$/\1/')
	echo "sign: using $name"
else
	# BATON_SIGN_ID may be a hash: look up the name to tell a Developer ID identity apart
	name=$(security find-identity -v -p codesigning | grep -F -- "$id" | head -1 | sed -E 's/^[^"]*"(.*)"$/\1/' || true)
	name=${name:-$id}
fi

sign() {
	codesign --force --options runtime "$1" --entitlements packaging/entitlements.plist --sign "$id" "$app"
}
if [[ $name != *"Developer ID Application"* ]]; then
	echo "sign: not a Developer ID identity, so no secure timestamp and no notarization. Fine for this Mac."
	sign --timestamp=none
elif ! sign --timestamp; then
	echo "sign: the Apple timestamp server didn't answer. Signed without a timestamp; notarization needs one, so sign again when online."
	sign --timestamp=none
fi

codesign --verify --deep --strict "$app"
echo "sign: $app verified"
