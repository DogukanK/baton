#!/bin/bash
# Builds dist/baton.app with a universal (arm64 + x86_64) binary. Unsigned; run scripts/sign.sh next.
set -euo pipefail
cd "$(dirname "$0")/.."

version=$(git describe --tags --always --dirty)
# CFBundleShortVersionString must be numeric: use the tag (v1.2.3 -> 1.2.3) when there is one.
short=$(git describe --tags --abbrev=0 2>/dev/null | sed -E 's/^v//' || true)
[[ $short =~ ^[0-9]+(\.[0-9]+){0,2}$ ]] || short=0.0.0
build=$(git rev-list --count HEAD)

export CGO_ENABLED=1 MACOSX_DEPLOYMENT_TARGET=13.0
SDKROOT=$(xcrun --sdk macosx --show-sdk-path)
export SDKROOT
export CGO_CFLAGS="-mmacosx-version-min=13.0" CGO_LDFLAGS="-mmacosx-version-min=13.0"

tmp=dist/build
rm -rf "$tmp" dist/baton.app
mkdir -p "$tmp"
for arch in arm64 amd64; do
	clang_arch=$arch
	[[ $arch == amd64 ]] && clang_arch=x86_64
	GOARCH=$arch CC="$(xcrun -f clang) -arch $clang_arch" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$tmp/baton-$arch" ./cmd/baton
done

app=dist/baton.app/Contents
mkdir -p "$app/MacOS" "$app/Resources"
lipo -create -output "$app/MacOS/baton" "$tmp/baton-arm64" "$tmp/baton-amd64"
cp assets/AppIcon.icns "$app/Resources/AppIcon.icns"
cp packaging/Info.plist "$app/Info.plist"
plutil -replace CFBundleShortVersionString -string "$short" "$app/Info.plist"
plutil -replace CFBundleVersion -string "$build" "$app/Info.plist"
rm -rf "$tmp"

echo "built dist/baton.app ($version, $short build $build): $(lipo -archs "$app/MacOS/baton")"
