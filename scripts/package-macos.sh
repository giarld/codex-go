#!/bin/sh
# Optional distribution image. Local builds only need build-macos.sh.
set -eu
cd "$(dirname "$0")/.."
./scripts/build-macos.sh
version=$(plutil -extract CFBundleShortVersionString raw bin/codex-go.app/Contents/Info.plist)

mkdir -p dist
stage=$(mktemp -d dist/.codex-go-package.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
root="$stage/image"
mkdir -p "$root"
ditto bin/codex-go.app "$root/codex-go.app"
codesign --verify --deep --strict --all-architectures "$root/codex-go.app"
ln -s /Applications "$root/Applications"
cp packaging/macos/安装说明.txt "$root/"

# Keep the uninstaller on the image so it can move the installed app to Trash.
uninstaller="$root/卸载 codex-go.app"
mkdir -p "$uninstaller/Contents/MacOS"
info="$uninstaller/Contents/Info.plist"
cp "$root/codex-go.app/Contents/Info.plist" "$info"
plutil -replace CFBundleIdentifier -string local.codex-go.uninstall "$info"
plutil -replace CFBundleExecutable -string Uninstall "$info"
plutil -replace CFBundleName -string "卸载 codex-go" "$info"
plutil -remove CFBundleIconFile "$info"
plutil -remove LSUIElement "$info"
plutil -lint "$info"
clang -O2 -fobjc-arc -arch arm64 -arch x86_64 -mmacosx-version-min=13.0 \
    -framework AppKit -framework UniformTypeIdentifiers packaging/macos/Uninstall.m \
    -o "$uninstaller/Contents/MacOS/Uninstall"
codesign --force --sign "${CODEX_GO_SIGN_IDENTITY:--}" "$uninstaller"
codesign --verify --deep --strict --all-architectures "$uninstaller"

name="codex-go-$version-macos-universal.dmg"
# Older diskutil versions have the subcommand but not --volumeName.
if diskutil image create from --help 2>&1 | grep -q -- '--volumeName'; then
    diskutil image create from --format UDZO --volumeName codex-go "$root" "$stage/$name"
else
    hdiutil create -quiet -format UDZO -volname codex-go -srcfolder "$root" "$stage/$name"
fi
hdiutil verify -quiet "$stage/$name"
(cd "$stage" && shasum -a 256 "$name" > "$name.sha256")
mv "$stage/$name" "$stage/$name.sha256" dist/
echo "已生成 dist/$name 和对应的 SHA-256 校验文件"
