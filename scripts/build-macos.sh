#!/bin/sh
# Build both native slices with the same macOS deployment target.
set -eu
cd "$(dirname "$0")/.."
mkdir -p bin
stage=$(mktemp -d bin/.codex-go-build.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
export GOOS=darwin CGO_ENABLED=1 MACOSX_DEPLOYMENT_TARGET=13.0
# Ad hoc signatures identify a single build. Use the same explicit signing
# identity across releases to let Keychain recognize the gateway after updates.
identity=${CODEX_GO_SIGN_IDENTITY:--}
# Include the target in the Go build cache key as well as the link step.
target="-mmacosx-version-min=$MACOSX_DEPLOYMENT_TARGET"
export CGO_CFLAGS="${CGO_CFLAGS:--O2 -g} $target"
export CGO_LDFLAGS="${CGO_LDFLAGS:--O2 -g} $target"
for arch in arm64 amd64; do
    GOARCH=$arch go build -tags='' -trimpath -ldflags="-s -w" -o "$stage/$arch" ./cmd/codex-go
done
lipo -create "$stage/arm64" "$stage/amd64" -output "$stage/codex-go"
codesign --force --sign "$identity" --identifier codex-go "$stage/codex-go"
codesign --verify --all-architectures "$stage/codex-go"
version=$("$stage/codex-go" version | sed -n 's/^codex-go \([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$/\1/p')
[ -n "$version" ] || { echo "无法识别 codex-go 版本" >&2; exit 1; }

app="$stage/codex-go.app"
contents="$app/Contents"
helper="$contents/Helpers/Gateway.app"
icons="$stage/codex-go.iconset"
mkdir -p "$contents/MacOS" "$contents/Resources" "$icons"

cp packaging/macos/Info.plist "$contents/Info.plist"
plutil -insert CFBundleVersion -string "$version" "$contents/Info.plist"
plutil -insert CFBundleShortVersionString -string "$version" "$contents/Info.plist"
plutil -lint "$contents/Info.plist"
# A status-bar process in the launcher's own bundle would receive Finder's
# reopen event instead of running Launcher again. Give it a distinct identity.
mkdir -p "$helper/Contents/MacOS"
cp "$contents/Info.plist" "$helper/Contents/Info.plist"
plutil -replace CFBundleIdentifier -string local.codex-go.gateway "$helper/Contents/Info.plist"
plutil -replace CFBundleExecutable -string codex-go "$helper/Contents/Info.plist"
plutil -remove CFBundleIconFile "$helper/Contents/Info.plist"
cp "$stage/codex-go" "$helper/Contents/MacOS/codex-go"
ln -s ../Helpers/Gateway.app/Contents/MacOS/codex-go "$contents/MacOS/codex-go"
codesign --force --sign "$identity" "$helper"
clang -O2 -fobjc-arc -arch arm64 -arch x86_64 -mmacosx-version-min=13.0 \
    -framework AppKit packaging/macos/Launcher.m -o "$contents/MacOS/Launcher"
mkdir -p "$contents/Resources/third_party"
cp third_party/*-LICENSE.txt "$contents/Resources/third_party/"

# Reuse the existing management page mark for Finder's standard icon sizes.
sed -n 's/.*<div class="brand"><svg [^>]*>\(.*\)<\/svg>codex-go.*/<svg xmlns="http:\/\/www.w3.org\/2000\/svg" width="1024" height="1024" viewBox="-4 -4 44 44">\1<\/svg>/p' \
    internal/admin/web/index.html > "$stage/icon.svg"
sips -s format png "$stage/icon.svg" --out "$stage/icon.png" >/dev/null
for size in 16 32 128 256 512; do
    sips -Z "$size" "$stage/icon.png" --out "$icons/icon_${size}x${size}.png" >/dev/null
    sips -Z "$((size * 2))" "$stage/icon.png" --out "$icons/icon_${size}x${size}@2x.png" >/dev/null
done
iconutil -c icns "$icons" -o "$contents/Resources/codex-go.icns"
codesign --force --sign "$identity" "$app"
codesign --verify --deep --strict --all-architectures "$app"

# Replace only an app previously built here. A failed build leaves it intact.
dest=bin/codex-go.app
if [ -e "$dest" ] || [ -L "$dest" ]; then
    if [ -L "$dest" ] || [ "$(plutil -extract CFBundleIdentifier raw "$dest/Contents/Info.plist" 2>/dev/null)" != "local.codex-go.launcher" ]; then
        echo "无法覆盖 $dest，请检查已有文件。" >&2
        exit 1
    fi
    mv "$dest" "$stage/previous.app"
fi
if ! mv "$app" "$dest"; then
    if [ -d "$stage/previous.app" ]; then mv "$stage/previous.app" "$dest"; fi
    exit 1
fi
mv "$stage/codex-go" bin/codex-go
echo "已生成 bin/codex-go.app 和 bin/codex-go，版本 $version"
