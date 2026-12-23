#!/bin/bash
# 在装有 Xcode 命令行工具的 Mac 上构建通用菜单栏应用。
set -euo pipefail
cd "$(dirname "$0")"
version=$(sed -n 's/^const version = "\([0-9.]*\)".*/\1/p' cmd/yogod/main.go)
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
app="$tmp/yogod/yogod.app"
exe="$app/Contents/MacOS/yogod"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources" dist
cp README.md LICENSE "$tmp/yogod/"

export CGO_ENABLED=1 MACOSX_DEPLOYMENT_TARGET=13.0
for arch in arm64 amd64; do
  GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$tmp/yogod-$arch" ./cmd/yogod
done
lipo -create "$tmp/yogod-arm64" "$tmp/yogod-amd64" -output "$exe"
lipo "$exe" -verify_arch arm64 x86_64

go run ./cmd/yogod/assets/generate.go -iconset "$tmp/yogod.iconset"
iconutil -c icns "$tmp/yogod.iconset" -o "$app/Contents/Resources/yogod.icns"
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>io.github.yogod</string>
  <key>CFBundleName</key><string>yogod</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleExecutable</key><string>yogod</string>
  <key>CFBundleIconFile</key><string>yogod.icns</string>
  <key>CFBundleVersion</key><string>$version</string>
  <key>CFBundleShortVersionString</key><string>$version</string>
  <key>LSMinimumSystemVersion</key><string>$MACOSX_DEPLOYMENT_TARGET</string>
  <key>LSUIElement</key><true/>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
PLIST
plutil -lint "$app/Contents/Info.plist"
codesign --force --sign - --identifier io.github.yogod "$app"
codesign --verify --strict --all-architectures "$app"
[[ "$("$exe" --version)" == "yogod $version" ]]
archive="yogod-v$version-macos-universal.zip"
(cd "$tmp" && zip -qr "$archive" yogod)
cp "$tmp/$archive" "dist/$archive"
echo "dist/$archive"
