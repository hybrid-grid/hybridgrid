#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "$0")/../.." && pwd)
cd "$repo"

usage() {
  printf '%s\n' 'Usage: scripts/desktop/package.sh [all|mac|win|linux|darwin|windows] [all|arm64|x64|x86] [both|coordinator|worker]' >&2
}

case "${1:-all}" in
  all) platforms=(darwin windows linux) ;;
  mac|darwin) platforms=(darwin) ;;
  win|windows) platforms=(windows) ;;
  linux) platforms=(linux) ;;
  *) usage; exit 2 ;;
esac
case "${2:-all}" in
  all) requested_arch=all ;;
  amd64|x64) requested_arch=amd64 ;;
  arm64) requested_arch=arm64 ;;
  386|x86) requested_arch=386 ;;
  *) usage; exit 2 ;;
esac
case "${3:-both}" in
  both) roles=(coordinator worker) ;;
  worker|coordinator) roles=("$3") ;;
  *) usage; exit 2 ;;
esac

targets=()
for platform in "${platforms[@]}"; do
  if [[ "$platform" == darwin ]]; then
    architectures=(arm64 amd64)
  else
    architectures=(arm64 amd64 386)
  fi
  for arch in "${architectures[@]}"; do
    if [[ "$requested_arch" == all || "$arch" == "$requested_arch" ]]; then
      targets+=("$platform/$arch")
    fi
  done
done
if [[ ${#targets[@]} -eq 0 ]]; then
  printf 'No supported target for the requested platform and architecture.\n' >&2
  exit 2
fi
if [[ "$(uname -s)" != Darwin ]]; then
  for target in "${targets[@]}"; do
    if [[ "$target" == darwin/* ]]; then
      printf 'macOS packaging needs macOS with Xcode command-line tools.\n' >&2
      exit 2
    fi
  done
fi

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
npm --prefix internal/observability/ui/web run build

build() {
  local platform=$1 arch=$2
  shift 2
  env GOOS="$platform" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath "$@"
}

package_target() {
  local platform=$1 arch=$2 platform_dir arch_name swift_arch target_dir
  local role label name release output installer ldflags app bin executable program
  local programs
  case "$arch" in
    amd64) arch_name=x64 ;;
    386) arch_name=x86 ;;
    arm64) arch_name=arm64 ;;
  esac
  target_dir="$stage/$platform/$arch"
  mkdir -p "$target_dir"
  if [[ "$platform" == darwin ]]; then
    platform_dir=mac
    swift_arch=$arch
    [[ "$arch" != amd64 ]] || swift_arch=x86_64
    xcrun swiftc -swift-version 5 -target "$swift_arch-apple-macos13.0" -O scripts/desktop/Tray.swift -o "$target_dir/hg-tray"
  elif [[ "$platform" == windows ]]; then
    platform_dir=win
  else
    platform_dir=linux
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
    release="$target_dir/$role"
    output="$repo/dist/desktop/$platform_dir/$label"
    mkdir -p "$release" "$output"

    if [[ "$platform" == windows ]]; then
      mkdir "$release/bin"
      ldflags="-s -w -H windowsgui -X main.buildRole=$role"
      build "$platform" "$arch" -ldflags="$ldflags" -o "$release/bin/hg-desktop.exe" ./cmd/hg-desktop
      for program in "${programs[@]}"; do
        build "$platform" "$arch" -ldflags='-s -w' -o "$release/bin/$program.exe" "./cmd/$program"
      done
      (cd "$release/bin" && zip -q -j "$release/payload.zip" ./*.exe)
      cp scripts/desktop/windows-setup.go.in "$release/main.go"
      installer="$output/HybridGrid${label}Setup-$arch_name.exe"
      build "$platform" "$arch" -ldflags="$ldflags" -o "$installer" "$release/main.go"
    elif [[ "$platform" == darwin ]]; then
      app="$release/image/$name.app"
      bin="$app/Contents/MacOS"
      mkdir -p "$bin"
      build "$platform" "$arch" -ldflags="-s -w -X main.buildRole=$role" -o "$bin/hg-desktop" ./cmd/hg-desktop
      for program in "${programs[@]}"; do
        build "$platform" "$arch" -ldflags='-s -w' -o "$bin/$program" "./cmd/$program"
      done
      cp "$target_dir/hg-tray" "$bin/hg-tray"
      sed -e "s/__ROLE__/$role/g" -e "s/__LABEL__/$label/g" scripts/desktop/Info.plist > "$app/Contents/Info.plist"
      for executable in "$bin/"*; do
        [[ "$executable" != "$bin/hg-desktop" ]] || continue
        codesign --force --sign "${HG_DESKTOP_CODESIGN_ID:--}" "$executable"
      done
      codesign --force --sign "${HG_DESKTOP_CODESIGN_ID:--}" "$app"
      ln -s /Applications "$release/image/Applications"
      installer="$output/HybridGrid$label-$arch_name.dmg"
      hdiutil create -volname "$name" -srcfolder "$release/image" -format UDZO -ov "$installer"
    else
      mkdir "$release/bin"
      ldflags="-s -w -X main.buildRole=$role"
      build "$platform" "$arch" -ldflags="$ldflags" -o "$release/bin/hg-desktop" ./cmd/hg-desktop
      for program in "${programs[@]}"; do
        build "$platform" "$arch" -ldflags='-s -w' -o "$release/bin/$program" "./cmd/$program"
      done
      cat > "$release/bin/README.txt" <<EOF
Hybrid-Grid $label for Linux ($arch_name)

Run ./hg-desktop to open the local control center. Enabling the service
starts it automatically at your next desktop login using XDG autostart.
The service continues in the background when you close the browser tab.
EOF
      installer="$output/HybridGrid${label}-linux-$arch_name.tar.gz"
      tar -C "$release/bin" -czf "$installer" .
    fi
    printf '%s\n' "$installer"
  done
}

for target in "${targets[@]}"; do
  package_target "${target%/*}" "${target#*/}"
done
