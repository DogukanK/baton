.PHONY: build test app sign notarize release install icon
build:
	go build -o bin/baton ./cmd/baton
test:
	go test ./...
# dist/baton.app, universal binary, unsigned
app:
	scripts/build-app.sh
# hardened runtime; identity from BATON_SIGN_ID or the only one in the Keychain
sign: app
	scripts/sign.sh
# needs a Developer ID signature and BATON_NOTARY_PROFILE; prints the setup steps otherwise
notarize:
	scripts/notarize.sh
# from a clean vX.Y.Z tag: build, sign, notarize, then dist/baton-X.Y.Z.zip and .dmg (signed, notarized, stapled)
release:
	scripts/release.sh
# copies the signed dist/baton.app to /Applications and runs baton install
install:
	scripts/install.sh
# regenerates assets/AppIcon.icns and the menu bar glyph from the SVGs; needs rsvg-convert (brew install librsvg)
icon:
	rm -rf dist/AppIcon.iconset && mkdir -p dist/AppIcon.iconset
	for z in 16 32 128 256 512; do \
		rsvg-convert -w $$z -h $$z assets/AppIcon.svg -o dist/AppIcon.iconset/icon_$${z}x$${z}.png; \
		rsvg-convert -w $$((z*2)) -h $$((z*2)) assets/AppIcon.svg -o dist/AppIcon.iconset/icon_$${z}x$${z}@2x.png; \
	done
	iconutil -c icns -o assets/AppIcon.icns dist/AppIcon.iconset
	rm -rf dist/AppIcon.iconset
	rsvg-convert -w 32 -h 32 assets/icon-template.svg -o assets/icon-template.png
