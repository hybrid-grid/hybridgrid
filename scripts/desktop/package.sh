#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "$0")/../.." && pwd)
cd "$repo"
platform=${1:?Usage: scripts/desktop/package.sh darwin|windows [arm64|amd64] [worker|coordinator]}
arch=${2:-$(go env GOARCH)}
case "$platform/$arch" in
  darwin/arm64|darwin/amd64|windows/arm64|windows/amd64) ;;
  *) printf 'Unsupported desktop target: %s/%s\n' "$platform" "$arch" >&2; exit 2 ;;
esac
case "${3:-both}" in
  both) roles=(coordinator worker) ;;
  worker|coordinator) roles=("$3") ;;
  *) printf 'Unsupported desktop role: %s\n' "$3" >&2; exit 2 ;;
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

if [[ "$platform" == darwin ]]; then
  swift_arch=$arch
  [[ "$arch" != amd64 ]] || swift_arch=x86_64
  xcrun swiftc -swift-version 5 -target "$swift_arch-apple-macos13.0" -O scripts/desktop/Tray.swift -o "$stage/hg-tray"
fi

for role in "${roles[@]}"; do
  if [[ "$role" == worker ]]; then
    label=Worker
    programs=(hg-worker)
  else
    label=Coordinator
    programs=(hg-coord hg-dashboard)
  fi
  name="Hybrid-Grid $label"
  release="$stage/$role"
  mkdir -p "$release"

  if [[ "$platform" == windows ]]; then
    mkdir "$release/bin"
    ldflags="-s -w -H windowsgui -X main.buildRole=$role"
    build -ldflags="$ldflags" -o "$release/bin/hg-desktop.exe" ./cmd/hg-desktop
    for program in "${programs[@]}"; do
      build -ldflags='-s -w' -o "$release/bin/$program.exe" "./cmd/$program"
    done
    (cd "$release/bin" && zip -q -j "$release/payload.zip" ./*.exe)
    cp scripts/desktop/windows-setup.go.in "$release/main.go"
    installer="$output/HybridGrid${label}Setup-$arch.exe"
    build -ldflags="$ldflags" -o "$installer" "$release/main.go"
  else
    app="$release/image/$name.app"
    bin="$app/Contents/MacOS"
    mkdir -p "$bin"
    build -ldflags="-s -w -X main.buildRole=$role" -o "$bin/hg-desktop" ./cmd/hg-desktop
    for program in "${programs[@]}"; do
      build -ldflags='-s -w' -o "$bin/$program" "./cmd/$program"
    done
    cp "$stage/hg-tray" "$bin/hg-tray"
    sed -e "s/__ROLE__/$role/g" -e "s/__LABEL__/$label/g" scripts/desktop/Info.plist > "$app/Contents/Info.plist"
    for executable in "$bin/"*; do
      codesign --force --sign "${HG_DESKTOP_CODESIGN_ID:--}" "$executable"
    done
    codesign --force --sign "${HG_DESKTOP_CODESIGN_ID:--}" "$app"
    ln -s /Applications "$release/image/Applications"
    installer="$output/HybridGrid$label-$arch.dmg"
    hdiutil create -volname "$name" -srcfolder "$release/image" -format UDZO -ov "$installer"
  fi
  printf '%s\n' "$installer"
done
