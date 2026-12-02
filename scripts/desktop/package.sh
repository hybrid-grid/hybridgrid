#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "$0")/../.." && pwd)
cd "$repo"
platform=${1:?Usage: scripts/desktop/package.sh darwin|windows [arm64|amd64]}
arch=${2:-$(go env GOARCH)}
case "$platform/$arch" in
  darwin/arm64|darwin/amd64|windows/arm64|windows/amd64) ;;
  *) printf 'Unsupported desktop target: %s/%s\n' "$platform" "$arch" >&2; exit 2 ;;
esac
if [[ "$platform" == darwin && "$(uname -s)" != Darwin ]]; then
  printf 'macOS packaging needs macOS with Xcode command-line tools.\n' >&2
  exit 2
fi

output="$repo/dist/desktop"
mkdir -p "$output"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

npm --prefix internal/observability/ui/web run build
build() {
  env GOOS="$platform" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath "$@"
}

if [[ "$platform" == windows ]]; then
  mkdir "$stage/bin"
  build -ldflags='-s -w -H windowsgui' -o "$stage/bin/hg-desktop.exe" ./cmd/hg-desktop
  for program in hg-worker hg-coord hg-dashboard; do
    build -ldflags='-s -w' -o "$stage/bin/$program.exe" "./cmd/$program"
  done
  (cd "$stage/bin" && zip -q -j "$stage/payload.zip" ./*.exe)
  cp scripts/desktop/windows-setup.go.in "$stage/main.go"
  build -ldflags='-s -w -H windowsgui' -o "$output/HybridGridSetup-$arch.exe" "$stage/main.go"
  printf '%s\n' "$output/HybridGridSetup-$arch.exe"
  exit
fi

app="$stage/image/Hybrid-Grid.app"
bin="$app/Contents/MacOS"
mkdir -p "$bin"
for program in hg-desktop hg-worker hg-coord hg-dashboard; do
  build -ldflags='-s -w' -o "$bin/$program" "./cmd/$program"
done
swift_arch=$arch
[[ "$arch" != amd64 ]] || swift_arch=x86_64
xcrun swiftc -swift-version 5 -target "$swift_arch-apple-macos13.0" -O scripts/desktop/Tray.swift -o "$bin/hg-tray"
cp scripts/desktop/Info.plist "$app/Contents/Info.plist"
for executable in "$bin/"*; do
  codesign --force --sign "${HG_DESKTOP_CODESIGN_ID:--}" "$executable"
done
codesign --force --sign "${HG_DESKTOP_CODESIGN_ID:--}" "$app"
ln -s /Applications "$stage/image/Applications"
hdiutil create -volname 'Hybrid-Grid' -srcfolder "$stage/image" -format UDZO -ov "$output/HybridGrid-$arch.dmg"
printf '%s\n' "$output/HybridGrid-$arch.dmg"
