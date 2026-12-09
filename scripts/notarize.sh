#!/bin/bash
# Notarizes and staples a signed dist/baton.app. Needs a Developer ID Application signature and a
# notarytool Keychain profile named in $BATON_NOTARY_PROFILE; without them it prints the setup steps
# and exits 0, since a locally signed app runs fine on the Mac that built it.
set -euo pipefail
cd "$(dirname "$0")/.."

# BATON_NOTARY_KEYCHAIN: the keychain holding the notarytool profile, when it is not the default one (CI)
kc=()
[[ -n ${BATON_NOTARY_KEYCHAIN:-} ]] && kc=(--keychain "$BATON_NOTARY_KEYCHAIN")

app=dist/baton.app
[[ -d $app ]] || { echo "notarize: $app not found. Run make sign first." >&2; exit 1; }

authority=$(codesign -dvv "$app" 2>&1 | sed -n 's/^Authority=//p' | head -1)
if [[ $authority != "Developer ID Application:"* || -z ${BATON_NOTARY_PROFILE:-} ]]; then
	cat <<EOF
notarize: skipped. Signed by: ${authority:-nobody}; BATON_NOTARY_PROFILE: ${BATON_NOTARY_PROFILE:-unset}.
Notarizing needs both of these, once:

  1. A Developer ID Application certificate: Xcode > Settings > Accounts, select your team,
     Manage Certificates, + > Developer ID Application.
  2. A notarytool profile (asks for an app-specific password from account.apple.com):
       xcrun notarytool store-credentials <profile> --apple-id <apple id> --team-id <team id>

Then:
  BATON_SIGN_ID="Developer ID Application: <name> (<team id>)" make sign
  BATON_NOTARY_PROFILE=<profile> make notarize
EOF
	exit 0
fi

zip=dist/baton.zip
rm -f "$zip"
ditto -c -k --keepParent "$app" "$zip"
out=$(xcrun notarytool submit "$zip" --keychain-profile "$BATON_NOTARY_PROFILE" ${kc[@]+"${kc[@]}"} --wait 2>&1) || true
echo "$out"
rm -f "$zip"
if ! grep -q 'status: Accepted' <<<"$out"; then
	echo "notarize: not accepted. Run xcrun notarytool log <submission id> --keychain-profile $BATON_NOTARY_PROFILE for details." >&2
	exit 1
fi
xcrun stapler staple "$app"
spctl -a -vv "$app"
