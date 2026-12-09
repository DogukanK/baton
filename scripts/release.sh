#!/bin/bash
# Builds the release files for the vX.Y.Z tag on HEAD: dist/baton-X.Y.Z.zip (what the app's updater installs) and
# dist/baton-X.Y.Z.dmg, both signed with baton's Developer ID, notarized and stapled. Needs a clean tree, a
# Developer ID Application identity (BATON_SIGN_ID or the only one in the Keychain) and BATON_NOTARY_PROFILE.
# Creates no tag and no GitHub release.
set -euo pipefail
cd "$(dirname "$0")/.."

# BATON_NOTARY_KEYCHAIN: the keychain holding the notarytool profile, when it is not the default one (CI)
kc=()
[[ -n ${BATON_NOTARY_KEYCHAIN:-} ]] && kc=(--keychain "$BATON_NOTARY_KEYCHAIN")


tag=$(git describe --tags --exact-match --dirty 2>/dev/null || true)
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "release: HEAD must be a vX.Y.Z tag with a clean tree (got ${tag:-no tag})." >&2; exit 1; }
dmgbuild=${DMGBUILD:-dmgbuild} # pipx install dmgbuild
command -v "$dmgbuild" >/dev/null || { echo "release: dmgbuild not found. Install it with: pipx install dmgbuild" >&2; exit 1; }
[[ -n ${BATON_NOTARY_PROFILE:-} ]] || { echo "release: set BATON_NOTARY_PROFILE. Run scripts/notarize.sh to see the setup steps." >&2; exit 1; }
v=${tag#v}

scripts/build-app.sh
scripts/sign.sh
app=dist/baton.app
info=$(codesign -dvv "$app" 2>&1)
authority=$(sed -n 's/^Authority=//p' <<<"$info" | head -1)
[[ $authority == "Developer ID Application:"* ]] || { echo "release: signed by ${authority:-nobody}, not a Developer ID." >&2; exit 1; }
scripts/notarize.sh
assess=$(spctl -a -t exec -vv "$app" 2>&1) || true
grep -q 'source=Notarized Developer ID' <<<"$assess" || { echo "release: $app is not notarized: $assess" >&2; exit 1; }

zip=dist/baton-$v.zip
dmg=dist/baton-$v.dmg
rm -f "$zip" "$dmg"
ditto -c -k --keepParent "$app" "$zip"

# the window: baton.app, an arrow, the Applications folder (packaging/dmg); dmgbuild also sets the volume icon
"$dmgbuild" -s packaging/dmg/settings.py -D app="$app" -D icon=assets/AppIcon.icns \
	-D background=packaging/dmg/background.png baton "$dmg"
codesign --force --timestamp --sign "$authority" "$dmg"

out=$(xcrun notarytool submit "$dmg" --keychain-profile "$BATON_NOTARY_PROFILE" ${kc[@]+"${kc[@]}"} --wait 2>&1) || true
echo "$out"
grep -q 'status: Accepted' <<<"$out" || { echo "release: $dmg not accepted. Run xcrun notarytool log <submission id> --keychain-profile $BATON_NOTARY_PROFILE for details." >&2; exit 1; }
xcrun stapler staple "$dmg"
spctl -a -t open --context context:primary-signature -vv "$dmg"

echo "release: built $zip and $dmg"
shasum -a 256 "$zip" "$dmg"
