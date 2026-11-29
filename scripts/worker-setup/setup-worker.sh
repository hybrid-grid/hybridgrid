#!/usr/bin/env bash
# One-command Hybrid-Grid worker bootstrap for Linux (apt / dnf / pacman) and macOS.
#
#   ./setup-worker.sh --coordinator 192.168.1.10:9000
#
# Installs a C/C++ compiler (gcc, g++, make) from the distro / Xcode CLT, obtains
# hg-worker (local binary, then GitHub release, then source build), opens the
# worker ports if a host firewall is active, starts the worker with an explicit
# coordinator / worker id / advertise address, optionally installs a systemd or
# launchd unit, and verifies the result. Re-running is safe and upgrades the binary.
# See scripts/worker-setup/README.md.
set -euo pipefail

RELEASE_REPO="hybrid-grid/hybridgrid"
FIREWALL_COMMENT="hybridgrid-worker"
SERVICE_NAME="hybridgrid-worker"

usage() {
  cat <<'EOF'
Usage: setup-worker.sh --coordinator HOST:PORT [options]

Required (unless --toolchain-only / --uninstall):
  --coordinator HOST:PORT     coordinator gRPC address            (env HG_COORDINATOR)

Options:
  --worker-id ID              unique worker id (default worker-<hostname>)  (env HG_WORKER_ID)
  --advertise-address IP:PORT LAN address the coordinator dials back (default: outbound IP toward the coordinator)
  --port N                    worker gRPC port, default 50052
  --http-port N               worker HTTP/health port, default 9090
  --max-parallel N            max parallel compile tasks (default: number of CPUs)
  --token TOKEN               coordinator auth token (env HG_TOKEN); stored mode 0600, never printed
  --install-dir DIR           default ~/.local/share/hybridgrid  (env HG_INSTALL_DIR)
  --binary PATH               use this hg-worker binary (default: next to this script, then a GitHub release)
  --version X.Y.Z             release version to download when no local binary (default: latest)
  --from-source               build hg-worker from the checkout this script lives in (needs Go)
  --gcc-major N               require gcc major N (Debian/Ubuntu: installs gcc-N/g++-N and pins them first on the
                              worker PATH; elsewhere: fails if the system gcc differs)  (env HG_GCC_MAJOR)
  --toolchain-only            only install/verify the compiler (for CLIENT machines); no worker
  --no-firewall               never touch ufw/firewalld/macOS application firewall
  --no-start                  install and verify, but do not start the worker
  --systemd [user|system]     install a systemd unit and let systemd run the worker (Linux; default: system if
                              root/sudo is available, else user)
  --launchd                   install a launchd LaunchAgent (macOS)
  --yes                       never prompt (this script never prompts; accepted for CI symmetry)
  --dry-run                   print every action without doing it
  --uninstall                 stop the worker; remove unit, firewall rules and the install dir
  -h, --help                  this help
EOF
}

# ------------------------------------------------------------------ output ---
if [ -t 1 ]; then
  C_RED=$'\033[31m'; C_GREEN=$'\033[32m'; C_YELLOW=$'\033[33m'; C_CYAN=$'\033[36m'; C_OFF=$'\033[0m'
else
  C_RED=""; C_GREEN=""; C_YELLOW=""; C_CYAN=""; C_OFF=""
fi
WARNINGS=()
step() { printf '\n%s==> %s%s\n' "$C_CYAN" "$*" "$C_OFF"; }
info() { printf '    %s\n' "$*"; }
ok() { printf '    %sOK:%s %s\n' "$C_GREEN" "$C_OFF" "$*"; }
warn() { WARNINGS+=("$*"); printf '    %sWARNING:%s %s\n' "$C_YELLOW" "$C_OFF" "$*" >&2; }
die() { printf '\n%sERROR:%s %s\n' "$C_RED" "$C_OFF" "$*" >&2; exit 1; }

# Run a mutating command, or just print it in --dry-run.
run() {
  if [ "$DRY_RUN" = 1 ]; then
    printf '    [dry-run] %s\n' "$*"
    return 0
  fi
  "$@"
}

# ----------------------------------------------------------------- defaults ---
COORDINATOR="${HG_COORDINATOR:-}"
WORKER_ID="${HG_WORKER_ID:-}"
ADVERTISE="${HG_ADVERTISE_ADDRESS:-}"
PORT=50052
HTTP_PORT=9090
MAX_PARALLEL=0
TOKEN="${HG_TOKEN:-}"
INSTALL_DIR="${HG_INSTALL_DIR:-$HOME/.local/share/hybridgrid}"
BINARY=""
WORKER_VERSION="latest"
FROM_SOURCE=0
GCC_MAJOR="${HG_GCC_MAJOR:-}"
TOOLCHAIN_ONLY=0
NO_FIREWALL=0
NO_START=0
SYSTEMD=""
LAUNCHD=0
DRY_RUN=0
UNINSTALL=0
PORT_SET=0
HTTP_PORT_SET=0
MAX_PARALLEL_SET=0

need_arg() { [ "$2" -ge 2 ] || die "option $1 needs a value (see --help)"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --coordinator) need_arg "$1" $#; COORDINATOR="$2"; shift 2 ;;
    --worker-id) need_arg "$1" $#; WORKER_ID="$2"; shift 2 ;;
    --advertise-address) need_arg "$1" $#; ADVERTISE="$2"; shift 2 ;;
    --port) need_arg "$1" $#; PORT="$2"; PORT_SET=1; shift 2 ;;
    --http-port) need_arg "$1" $#; HTTP_PORT="$2"; HTTP_PORT_SET=1; shift 2 ;;
    --max-parallel) need_arg "$1" $#; MAX_PARALLEL="$2"; MAX_PARALLEL_SET=1; shift 2 ;;
    --token) need_arg "$1" $#; TOKEN="$2"; shift 2 ;;
    --install-dir) need_arg "$1" $#; INSTALL_DIR="$2"; shift 2 ;;
    --binary) need_arg "$1" $#; BINARY="$2"; shift 2 ;;
    --version) need_arg "$1" $#; WORKER_VERSION="$2"; shift 2 ;;
    --from-source) FROM_SOURCE=1; shift ;;
    --gcc-major) need_arg "$1" $#; GCC_MAJOR="$2"; shift 2 ;;
    --toolchain-only) TOOLCHAIN_ONLY=1; shift ;;
    --no-firewall) NO_FIREWALL=1; shift ;;
    --no-start) NO_START=1; shift ;;
    --systemd)
      if [ $# -ge 2 ] && { [ "$2" = user ] || [ "$2" = system ]; }; then SYSTEMD="$2"; shift 2; else SYSTEMD="auto"; shift; fi ;;
    --launchd) LAUNCHD=1; shift ;;
    --yes|-y) shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "unknown option: $1" ;;
  esac
done

if [ "$UNINSTALL" = 0 ] && [ "$TOOLCHAIN_ONLY" = 0 ] && ! command -v curl >/dev/null 2>&1; then
  die "curl is required (health checks and release download). Install it with your package manager and re-run."
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_DIR="${INSTALL_DIR/#\~/$HOME}"
case "$INSTALL_DIR" in /*) ;; *) INSTALL_DIR="$PWD/$INSTALL_DIR" ;; esac
BIN_DIR="$INSTALL_DIR/bin"
SHIM_DIR="$INSTALL_DIR/toolchain-bin"
LOG_DIR="$INSTALL_DIR/logs"
LOG_FILE="$LOG_DIR/worker.log"
WORKER_BIN="$BIN_DIR/hg-worker"
HGBUILD_BIN="$BIN_DIR/hgbuild"
START_SCRIPT="$INSTALL_DIR/start-worker.sh"
TOKEN_FILE="$INSTALL_DIR/worker.token"
STATE_FILE="$INSTALL_DIR/install.env"
PID_FILE="$INSTALL_DIR/worker.pid"

OS="$(uname -s)"
case "$OS" in
  Linux) GOOS=linux ;;
  Darwin) GOOS=darwin ;;
  *) die "unsupported OS '$OS' (Linux and macOS only; use setup-worker.ps1 on Windows)" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) GOARCH=amd64 ;;
  aarch64|arm64) GOARCH=arm64 ;;
  *) GOARCH="" ;;
esac

SUDO=""
if [ "$(id -u)" -ne 0 ] && command -v sudo >/dev/null 2>&1; then SUDO="sudo"; fi
as_root() {
  if [ "$(id -u)" -eq 0 ]; then run "$@"; elif [ -n "$SUDO" ]; then run "$SUDO" "$@"; else
    die "need root for: $*  (re-run as root or install sudo)"
  fi
}
have_root() { [ "$(id -u)" -eq 0 ] || [ -n "$SUDO" ]; }

# ------------------------------------------------------------ saved state ---
state_get() { # key -> value from install.env (no eval)
  [ -f "$STATE_FILE" ] || return 0
  local line
  while IFS= read -r line; do
    case "$line" in "$1="*) printf '%s' "${line#*=}"; return 0 ;; esac
  done <"$STATE_FILE"
}
FW_ADDED="$(state_get FIREWALL)"
SAVED_UNIT="$(state_get UNIT)"

# --------------------------------------------------------------- stop worker ---
stop_worker() {
  local pid=""
  if [ "$GOOS" = linux ] && command -v systemctl >/dev/null 2>&1; then
    if systemctl is-active --quiet "$SERVICE_NAME" 2>/dev/null; then
      info "stopping systemd service $SERVICE_NAME"
      as_root systemctl stop "$SERVICE_NAME" || true
    fi
    if systemctl --user is-active --quiet "$SERVICE_NAME" 2>/dev/null; then
      info "stopping systemd user service $SERVICE_NAME"
      run systemctl --user stop "$SERVICE_NAME" || true
    fi
  fi
  if [ "$GOOS" = darwin ] && [ -f "$HOME/Library/LaunchAgents/com.hybridgrid.worker.plist" ]; then
    run launchctl unload "$HOME/Library/LaunchAgents/com.hybridgrid.worker.plist" 2>/dev/null || true
  fi
  if [ -f "$PID_FILE" ]; then
    pid="$(cat "$PID_FILE" 2>/dev/null || true)"
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      info "stopping worker (pid $pid)"
      if [ "$DRY_RUN" = 0 ]; then
        kill "$pid" 2>/dev/null || true
        for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
        kill -9 "$pid" 2>/dev/null || true
      fi
    fi
    run rm -f "$PID_FILE"
  fi
}

# --------------------------------------------------------------- firewall ---
fw_remove() {
  command -v ufw >/dev/null 2>&1 && ufw_active && {
    for p in "$PORT" "$HTTP_PORT"; do as_root ufw delete allow "$p/tcp" >/dev/null 2>&1 || true; done
  }
  if command -v firewall-cmd >/dev/null 2>&1 && firewalld_active; then
    for p in "$PORT" "$HTTP_PORT"; do as_root firewall-cmd --permanent --remove-port="$p/tcp" >/dev/null 2>&1 || true; done
    as_root firewall-cmd --reload >/dev/null 2>&1 || true
  fi
}
ufw_active() { [ -n "$(ufw_status)" ]; }
ufw_status() { # prints "active" if ufw is active (needs root to read status)
  command -v ufw >/dev/null 2>&1 || return 0
  local out
  if [ "$(id -u)" -eq 0 ]; then out="$(ufw status 2>/dev/null || true)"; elif [ -n "$SUDO" ]; then out="$($SUDO -n ufw status 2>/dev/null || true)"; else out=""; fi
  case "$out" in *"Status: active"*) echo active ;; esac
}
firewalld_active() {
  command -v firewall-cmd >/dev/null 2>&1 || return 1
  [ "$(firewall-cmd --state 2>/dev/null || true)" = running ]
}

# ----------------------------------------------------------------- uninstall ---
if [ "$UNINSTALL" = 1 ]; then
  step "Uninstalling"
  [ "$DRY_RUN" = 1 ] && printf '    *** DRY RUN ***\n'
  # restore ports used by the previous install, if recorded
  [ "$PORT_SET" = 0 ] && PORT="$(state_get PORT)" && PORT="${PORT:-50052}"
  [ "$HTTP_PORT_SET" = 0 ] && HTTP_PORT="$(state_get HTTP_PORT)" && HTTP_PORT="${HTTP_PORT:-9090}"
  stop_worker
  if [ "$GOOS" = linux ]; then
    unit="/etc/systemd/system/$SERVICE_NAME.service"
    if [ -f "$unit" ]; then
      as_root systemctl disable "$SERVICE_NAME" >/dev/null 2>&1 || true
      as_root rm -f "$unit"
      as_root systemctl daemon-reload || true
      info "removed $unit"
    fi
    if [ -f "$HOME/.config/systemd/user/$SERVICE_NAME.service" ]; then
      run systemctl --user disable "$SERVICE_NAME" >/dev/null 2>&1 || true
      run rm -f "$HOME/.config/systemd/user/$SERVICE_NAME.service"
      run systemctl --user daemon-reload 2>/dev/null || true
      info "removed user unit"
    fi
  else
    run rm -f "$HOME/Library/LaunchAgents/com.hybridgrid.worker.plist"
  fi
  if [ -n "$FW_ADDED" ] && [ "$NO_FIREWALL" = 0 ]; then fw_remove; info "removed firewall rules added by this script ($FW_ADDED)"; fi
  if [ -d "$INSTALL_DIR" ]; then
    if [ -f "$STATE_FILE" ] || [ -z "$(ls -A "$INSTALL_DIR" 2>/dev/null || true)" ]; then
      run rm -rf "$INSTALL_DIR"
      info "removed $INSTALL_DIR"
    else
      warn "$INSTALL_DIR has no install.env; not deleting it."
    fi
  fi
  printf '\nUninstall complete. Distro packages (gcc, g++, make) are left installed.\n'
  exit 0
fi

# ------------------------------------------------------ restore saved settings ---
if [ "$TOOLCHAIN_ONLY" = 0 ]; then
  [ -z "$COORDINATOR" ] && COORDINATOR="$(state_get COORDINATOR)"
  [ -z "$WORKER_ID" ] && WORKER_ID="$(state_get WORKER_ID)"
  if [ "$PORT_SET" = 0 ]; then PORT="$(state_get PORT)"; PORT="${PORT:-50052}"; fi
  if [ "$HTTP_PORT_SET" = 0 ]; then HTTP_PORT="$(state_get HTTP_PORT)"; HTTP_PORT="${HTTP_PORT:-9090}"; fi
  if [ "$MAX_PARALLEL_SET" = 0 ]; then MAX_PARALLEL="$(state_get MAX_PARALLEL)"; MAX_PARALLEL="${MAX_PARALLEL:-0}"; fi
  if [ -z "$SYSTEMD" ] && [ -n "$SAVED_UNIT" ] && [ "$LAUNCHD" = 0 ]; then
    case "$SAVED_UNIT" in system|user) SYSTEMD="$SAVED_UNIT" ;; launchd) LAUNCHD=1 ;; esac
  fi
  [ -n "$COORDINATOR" ] || die "--coordinator HOST:PORT is required (or set HG_COORDINATOR). Example: ./setup-worker.sh --coordinator 192.168.1.10:9000"
  case "$COORDINATOR" in
    *:*) ;;
    *) info "no port given, assuming the default coordinator port: $COORDINATOR:9000"; COORDINATOR="$COORDINATOR:9000" ;;
  esac
  COORD_HOST="${COORDINATOR%:*}"
  COORD_PORT="${COORDINATOR##*:}"
  case "$COORD_PORT" in ''|*[!0-9]*) die "--coordinator must look like host:port (got '$COORDINATOR')" ;; esac
  for v in "$PORT" "$HTTP_PORT"; do case "$v" in ''|*[!0-9]*) die "ports must be numbers (got '$v')" ;; esac; done
  [ "$PORT" != "$HTTP_PORT" ] || die "--port and --http-port must differ"
  case "$TOKEN" in *'"'*|*$'\n'*|*"'"*) die "--token must not contain quotes or line breaks" ;; esac
  if [ -z "$WORKER_ID" ]; then
    WORKER_ID="worker-$(uname -n | cut -d. -f1 | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9._\n-' '-' | sed 's/-*$//')"
  fi
  case "$WORKER_ID" in *[!A-Za-z0-9._-]*|'') die "--worker-id may only contain letters, digits, '.', '_' and '-' (got '$WORKER_ID')" ;; esac
fi

# ----------------------------------------------------------- network helpers ---
resolve_ipv4() { # host -> IPv4 on stdout
  local h="$1"
  if printf '%s' "$h" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$'; then printf '%s' "$h"; return 0; fi
  if command -v getent >/dev/null 2>&1; then getent ahostsv4 "$h" 2>/dev/null | awk 'NR==1{print $1}'; return 0; fi
  if command -v dscacheutil >/dev/null 2>&1; then dscacheutil -q host -a name "$h" 2>/dev/null | awk '/^ip_address:/{print $2; exit}'; return 0; fi
  return 0
}
outbound_ip() { # target ip -> local source ip toward it
  local target="$1" out=""
  if [ "$GOOS" = linux ] && command -v ip >/dev/null 2>&1; then
    out="$(ip -4 route get "$target" 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src"){print $(i+1); exit}}')"
  elif [ "$GOOS" = darwin ]; then
    local ifc
    ifc="$(route -n get "$target" 2>/dev/null | awk '/interface:/{print $2; exit}')"
    [ -n "$ifc" ] && out="$(ipconfig getifaddr "$ifc" 2>/dev/null || true)"
  fi
  if [ -z "$out" ] && command -v python3 >/dev/null 2>&1; then
    out="$(python3 - "$target" <<'PY' 2>/dev/null || true
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.connect((sys.argv[1], 9))
print(s.getsockname()[0])
PY
)"
  fi
  printf '%s' "$out"
}
tcp_reachable() { # host port
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$1" "$2" <<'PY' >/dev/null 2>&1
import socket, sys
socket.create_connection((sys.argv[1], int(sys.argv[2])), 4).close()
PY
    return $?
  fi
  (exec 3<>"/dev/tcp/$1/$2") >/dev/null 2>&1
}
health_ok() { curl -fsS --max-time 3 "http://127.0.0.1:$HTTP_PORT/health" >/dev/null 2>&1; }

# ------------------------------------------------------------- compiler setup ---
DISTRO=""
PKG=""
detect_distro() {
  if [ "$GOOS" = darwin ]; then DISTRO="macos"; PKG="xcode"; return; fi
  local id="" like=""
  if [ -r /etc/os-release ]; then
    # shellcheck disable=SC1091
    id="$(. /etc/os-release && printf '%s' "${ID:-}")"
    # shellcheck disable=SC1091
    like="$(. /etc/os-release && printf '%s' "${ID_LIKE:-}")"
  fi
  DISTRO="$id"
  case " $id $like " in
    *" debian "*|*" ubuntu "*) PKG=apt ;;
    *" fedora "*|*" rhel "*|*" centos "*) PKG=dnf ;;
    *" arch "*) PKG=pacman ;;
  esac
  if [ -z "$PKG" ]; then
    if command -v apt-get >/dev/null 2>&1; then PKG=apt
    elif command -v dnf >/dev/null 2>&1; then PKG=dnf
    elif command -v pacman >/dev/null 2>&1; then PKG=pacman
    fi
  fi
  [ -n "$PKG" ] || die "unsupported distro '${DISTRO:-unknown}': install gcc, g++ and make manually, then re-run with the compiler on PATH (supported: Debian/Ubuntu apt, Fedora/RHEL dnf, Arch pacman)."
}

gcc_major_of() { "$1" -dumpversion 2>/dev/null | cut -d. -f1; }

install_compiler() {
  detect_distro
  info "OS: $GOOS, distro: ${DISTRO:-n/a}, package manager: $PKG"
  case "$PKG" in
    apt)
      local pk="gcc g++ make"
      [ -n "$GCC_MAJOR" ] && pk="gcc-$GCC_MAJOR g++-$GCC_MAJOR make gcc g++"
      if ! { command -v gcc && command -v g++ && command -v make; } >/dev/null 2>&1 || [ -n "$GCC_MAJOR" ]; then
        as_root env DEBIAN_FRONTEND=noninteractive apt-get update -qq
        # shellcheck disable=SC2086
        as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq $pk
      fi ;;
    dnf)
      if ! { command -v gcc && command -v g++ && command -v make; } >/dev/null 2>&1; then
        as_root dnf install -y gcc gcc-c++ make
      fi ;;
    pacman)
      if ! { command -v gcc && command -v g++ && command -v make; } >/dev/null 2>&1; then
        as_root pacman -S --needed --noconfirm gcc make || {
          warn "pacman could not find the packages (stale sync databases?); refreshing them and retrying"
          as_root pacman -Sy --needed --noconfirm gcc make
        }
      fi ;;
    xcode)
      if ! xcode-select -p >/dev/null 2>&1 || ! command -v clang >/dev/null 2>&1; then
        if [ "$DRY_RUN" = 1 ]; then info "[dry-run] xcode-select --install"; else
          xcode-select --install >/dev/null 2>&1 || true
          die "Xcode Command Line Tools are not installed. A system dialog has been opened (or run 'xcode-select --install' in a terminal); finish the installation, then re-run this script."
        fi
      fi
      if ! command -v brew >/dev/null 2>&1; then
        info "Homebrew not found (not required; Apple clang provides gcc/g++ shims)."
      fi ;;
  esac
}

# Pin a specific gcc major with a PATH shim dir (symlinks gcc/g++/cc/c++ -> gcc-N/g++-N).
setup_shims() {
  [ -n "$GCC_MAJOR" ] || { run rm -rf "$SHIM_DIR"; return 0; }
  if [ "$DRY_RUN" = 1 ]; then info "[dry-run] create $SHIM_DIR with gcc/g++ -> gcc-$GCC_MAJOR/g++-$GCC_MAJOR"; return 0; fi
  local g gpp
  g="$(command -v "gcc-$GCC_MAJOR" || true)"; gpp="$(command -v "g++-$GCC_MAJOR" || true)"
  if [ -z "$g" ] || [ -z "$gpp" ]; then
    local sysmaj
    sysmaj="$(gcc_major_of gcc || true)"
    if [ "$sysmaj" = "$GCC_MAJOR" ]; then return 0; fi
    die "gcc $GCC_MAJOR is not available (system gcc is '${sysmaj:-none}'). On Debian/Ubuntu this script installs gcc-$GCC_MAJOR automatically; elsewhere install it yourself (e.g. a gcc-toolset) or pick a matching --gcc-major."
  fi
  mkdir -p "$SHIM_DIR"
  ln -sf "$g" "$SHIM_DIR/gcc"; ln -sf "$g" "$SHIM_DIR/cc"
  ln -sf "$gpp" "$SHIM_DIR/g++"; ln -sf "$gpp" "$SHIM_DIR/c++"
}

verify_compiler() {
  [ "$DRY_RUN" = 1 ] && { info "[dry-run] verify gcc/g++ and compile hello world"; return 0; }
  local gccv gppv
  gccv="$(gcc --version 2>&1 | head -n1)" || die "gcc not working after install"
  gppv="$(g++ --version 2>&1 | head -n1)" || die "g++ not working after install"
  GCC_VERSION_LINE="$gccv"
  ok "gcc: $gccv"
  ok "g++: $gppv"
  if [ -n "$GCC_MAJOR" ]; then
    local m
    m="$(gcc_major_of gcc)"
    [ "$m" = "$GCC_MAJOR" ] || die "gcc major is $m but --gcc-major $GCC_MAJOR was requested"
  fi
  local tmp
  tmp="$(mktemp -d)"
  VERIFY_TMP="$tmp"
  printf '#include <stdio.h>\nint main(void){ puts("hello from gcc"); return 0; }\n' >"$tmp/hello.c"
  printf '#include <iostream>\nint main(){ std::cout << "hello from g++" << std::endl; return 0; }\n' >"$tmp/hello.cpp"
  gcc "$tmp/hello.c" -o "$tmp/hello_c" || die "gcc could not compile a C hello world"
  [ "$("$tmp/hello_c")" = "hello from gcc" ] || die "compiled C program misbehaved"
  g++ "$tmp/hello.cpp" -o "$tmp/hello_cpp" || die "g++ could not compile a C++ hello world"
  [ "$("$tmp/hello_cpp")" = "hello from g++" ] || die "compiled C++ program misbehaved"
  ok "compiled and ran hello world (C and C++)"
}

# ---------------------------------------------------------------- binary ---
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi
}

obtain_binary() { # sets SRC_WORKER, SRC_HGBUILD, SRC_KIND, STAGE
  SRC_WORKER=""; SRC_HGBUILD=""; SRC_KIND=""
  STAGE="$(mktemp -d)"
  if [ -n "$BINARY" ]; then
    [ -f "$BINARY" ] || die "--binary not found: $BINARY"
    SRC_WORKER="$BINARY"; SRC_KIND="local (--binary)"
    [ -f "$(dirname "$BINARY")/hgbuild" ] && SRC_HGBUILD="$(dirname "$BINARY")/hgbuild"
    return 0
  fi
  if [ "$FROM_SOURCE" = 0 ]; then
    if [ -f "$SCRIPT_DIR/hg-worker" ]; then
      SRC_WORKER="$SCRIPT_DIR/hg-worker"; SRC_KIND="local (next to script)"
      [ -f "$SCRIPT_DIR/hgbuild" ] && SRC_HGBUILD="$SCRIPT_DIR/hgbuild"
      return 0
    fi
    if release_binary; then return 0; fi
  fi
  local repo="" probe="$SCRIPT_DIR"
  for _ in 1 2 3 4; do
    if [ -f "$probe/go.mod" ] && [ -d "$probe/cmd/hg-worker" ]; then repo="$probe"; break; fi
    probe="$(dirname "$probe")"
  done
  if [ -n "$repo" ] && command -v go >/dev/null 2>&1; then
    info "building hg-worker from source in $repo"
    (cd "$repo" && go build -o "$STAGE/hg-worker" ./cmd/hg-worker && go build -o "$STAGE/hgbuild" ./cmd/hgbuild) || die "go build failed"
    SRC_WORKER="$STAGE/hg-worker"; SRC_HGBUILD="$STAGE/hgbuild"; SRC_KIND="built from source"
    return 0
  fi
  die "no hg-worker binary available. Do one of: put hg-worker next to this script (or pass --binary FILE); allow access to https://github.com/$RELEASE_REPO/releases; or install Go and run this script from a source checkout."
}

release_binary() {
  [ -n "$GOARCH" ] || { warn "unsupported CPU architecture $(uname -m) for release binaries"; return 1; }
  command -v curl >/dev/null 2>&1 || { warn "curl not found; cannot download a release"; return 1; }
  local ver="$WORKER_VERSION"
  if [ "$ver" = latest ]; then
    # The /releases/latest redirect is not subject to the anonymous API rate limit
    # (which CI runners and shared NATs hit easily); the API is only a fallback.
    ver="$(curl -fsSL --retry 3 -o /dev/null -w '%{url_effective}' "https://github.com/$RELEASE_REPO/releases/latest" 2>/dev/null || true)"
    case "$ver" in */releases/tag/*) ver="${ver##*/}" ;; *) ver="" ;; esac
    if [ -z "$ver" ]; then
      ver="$(curl -fsSL --retry 3 -H 'User-Agent: hybridgrid-worker-setup' "https://api.github.com/repos/$RELEASE_REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n1)" || true
    fi
    [ -n "$ver" ] || { warn "could not resolve the latest release from GitHub"; return 1; }
  fi
  ver="${ver#v}"
  local asset="hybridgrid_${ver}_${GOOS}_${GOARCH}.tar.gz"
  local base="https://github.com/$RELEASE_REPO/releases/download/v$ver"
  info "release: $base/$asset"
  [ "$DRY_RUN" = 1 ] && { SRC_WORKER="$STAGE/hg-worker"; SRC_KIND="release v$ver"; return 0; }
  curl -fsSL --retry 3 -o "$STAGE/checksums.txt" "$base/checksums.txt" || { warn "could not download checksums.txt for v$ver"; return 1; }
  curl -fsSL --retry 3 -o "$STAGE/$asset" "$base/$asset" || { warn "could not download $asset"; return 1; }
  local want got
  want="$(awk -v a="$asset" '$2==a || $2=="*"a {print $1}' "$STAGE/checksums.txt" | head -n1)"
  [ -n "$want" ] || { warn "checksums.txt does not list $asset"; return 1; }
  got="$(sha256_of "$STAGE/$asset")"
  [ "$got" = "$want" ] || die "SHA-256 mismatch for $asset (expected $want, got $got). The download was discarded."
  ok "release archive SHA-256 verified against checksums.txt"
  mkdir -p "$STAGE/x"
  tar -xzf "$STAGE/$asset" -C "$STAGE/x" || { warn "could not extract $asset"; return 1; }
  [ -f "$STAGE/x/hg-worker" ] || { warn "hg-worker missing from $asset"; return 1; }
  SRC_WORKER="$STAGE/x/hg-worker"
  [ -f "$STAGE/x/hgbuild" ] && SRC_HGBUILD="$STAGE/x/hgbuild"
  SRC_KIND="release v$ver"
  return 0
}

# ============================================================== main flow ===
GCC_VERSION_LINE=""
STAGE=""
VERIFY_TMP=""
cleanup() {
  [ -z "$STAGE" ] || rm -rf "$STAGE"
  [ -z "$VERIFY_TMP" ] || rm -rf "$VERIFY_TMP"
  return 0
}
trap cleanup EXIT

printf 'Hybrid-Grid worker setup (%s)\n' "$GOOS"
[ "$DRY_RUN" = 1 ] && printf '*** DRY RUN: nothing will be changed ***\n'

step "Installing compiler"
if [ "$DRY_RUN" = 0 ]; then mkdir -p "$INSTALL_DIR"; fi
install_compiler
setup_shims
# The worker process (and everything below) sees the pinned compiler first.
[ -d "$SHIM_DIR" ] && PATH="$SHIM_DIR:$PATH"
export PATH
verify_compiler

if [ "$TOOLCHAIN_ONLY" = 1 ]; then
  printf '\n%s================================================================%s\n' "$C_GREEN" "$C_OFF"
  printf ' Toolchain ready: %s\n' "${GCC_VERSION_LINE:-gcc}"
  # shellcheck disable=SC2016
  [ -d "$SHIM_DIR" ] && printf ' Pinned gcc shims: %s  (add to PATH: export PATH="%s:$PATH")\n' "$SHIM_DIR" "$SHIM_DIR"
  printf ' IMPORTANT: workers and clients must run the same gcc MAJOR version;\n'
  printf ' the coordinator is gaining a toolchain-match check that will refuse mismatched pairs.\n'
  printf '%s================================================================%s\n' "$C_GREEN" "$C_OFF"
  exit 0
fi

step "Obtaining hg-worker"
obtain_binary
info "source: $SRC_KIND"
if [ "$DRY_RUN" = 1 ]; then
  info "[dry-run] stop running worker, install hg-worker to $WORKER_BIN"
  WORKER_VERSION_TEXT=""
else
  mkdir -p "$BIN_DIR" "$LOG_DIR"
  if [ ! -f "$WORKER_BIN" ] || [ "$(sha256_of "$WORKER_BIN")" != "$(sha256_of "$SRC_WORKER")" ]; then
    stop_worker
    if [ -f "$WORKER_BIN" ]; then ok "worker binary upgraded"; else ok "worker binary installed"; fi
    install -m 0755 "$SRC_WORKER" "$WORKER_BIN.new"
    mv -f "$WORKER_BIN.new" "$WORKER_BIN"
  else
    ok "worker binary already up to date"
  fi
  [ -n "$SRC_HGBUILD" ] && install -m 0755 "$SRC_HGBUILD" "$HGBUILD_BIN"
  WORKER_VERSION_TEXT="$("$WORKER_BIN" version 2>&1)" || die "$WORKER_BIN does not run (wrong architecture?): $WORKER_VERSION_TEXT"
  info "version: $WORKER_VERSION_TEXT"
fi

# advertise address
if [ -z "$ADVERTISE" ]; then
  COORD_IP="$(resolve_ipv4 "$COORD_HOST")"
  [ -n "$COORD_IP" ] || die "could not resolve coordinator host '$COORD_HOST'. Use an IP address or pass --advertise-address explicitly."
  LAN_IP="$(outbound_ip "$COORD_IP")"
  [ -n "$LAN_IP" ] || die "could not detect the LAN IP toward $COORD_IP. Pass --advertise-address IP:$PORT explicitly."
  ADVERTISE="$LAN_IP:$PORT"
else
  case "$ADVERTISE" in *:*) ;; *) ADVERTISE="$ADVERTISE:$PORT" ;; esac
fi
info "coordinator : $COORDINATOR"
info "worker id   : $WORKER_ID"
info "advertise   : $ADVERTISE"
info "ports       : gRPC $PORT, HTTP $HTTP_PORT"

# ---------------------------------------------------------------- launcher ---
step "Writing launcher"
launcher_text() {
  cat <<EOF
#!/usr/bin/env bash
# Generated by setup-worker.sh - re-run the script to change settings; edits are overwritten.
set -eu
EOF
  # shellcheck disable=SC2016
  if [ -d "$SHIM_DIR" ]; then printf 'PATH=%q:"$PATH"\n' "$SHIM_DIR"; fi
  cat <<'EOF'
export PATH
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
extra=()
if [ -f "$here/worker.token" ]; then extra=(--token "$(cat "$here/worker.token")"); fi
EOF
  printf 'exec %q serve --coordinator %q --worker-id %q --advertise-address %q --port %q --http-port %q' \
    "$WORKER_BIN" "$COORDINATOR" "$WORKER_ID" "$ADVERTISE" "$PORT" "$HTTP_PORT"
  [ "$MAX_PARALLEL" -gt 0 ] 2>/dev/null && printf ' --max-parallel %q' "$MAX_PARALLEL"
  # shellcheck disable=SC2016
  printf ' ${extra[@]+"${extra[@]}"}\n'
}
if [ "$DRY_RUN" = 1 ]; then
  info "[dry-run] write $START_SCRIPT:"
  launcher_text | sed 's/^/        /'
  [ -n "$TOKEN" ] && info "[dry-run] write token (hidden) to $TOKEN_FILE mode 0600"
else
  launcher_text >"$START_SCRIPT"
  chmod 0755 "$START_SCRIPT"
  if [ -n "$TOKEN" ]; then
    (umask 077; printf '%s' "$TOKEN" >"$TOKEN_FILE")
    chmod 0600 "$TOKEN_FILE"
    info "token stored in worker.token (mode 0600); it is passed to hg-worker via --token"
  elif [ -f "$TOKEN_FILE" ]; then info "keeping the token saved by a previous run"; fi
fi

# ---------------------------------------------------------------- firewall ---
FIREWALL_STATUS="skipped (--no-firewall)"
FW_RECORD=""
if [ "$NO_FIREWALL" = 0 ]; then
  step "Host firewall"
  if [ "$GOOS" = linux ]; then
    if command -v ufw >/dev/null 2>&1 && [ -n "$(ufw_status)" ]; then
      for p in "$PORT" "$HTTP_PORT"; do as_root ufw allow "$p/tcp" comment "$FIREWALL_COMMENT" >/dev/null; done
      FIREWALL_STATUS="ufw: allowed TCP $PORT, $HTTP_PORT"; FW_RECORD="ufw"
    elif firewalld_active; then
      for p in "$PORT" "$HTTP_PORT"; do as_root firewall-cmd --permanent --add-port="$p/tcp" >/dev/null; done
      as_root firewall-cmd --reload >/dev/null
      FIREWALL_STATUS="firewalld: opened TCP $PORT, $HTTP_PORT"; FW_RECORD="firewalld"
    else
      FIREWALL_STATUS="no active ufw/firewalld detected - nothing changed"
    fi
  else
    fwtool=/usr/libexec/ApplicationFirewall/socketfilterfw
    if [ -x "$fwtool" ] && [ "$($fwtool --getglobalstate 2>/dev/null | grep -c enabled || true)" -gt 0 ]; then
      as_root "$fwtool" --add "$WORKER_BIN" >/dev/null || true
      as_root "$fwtool" --unblockapp "$WORKER_BIN" >/dev/null || true
      FIREWALL_STATUS="macOS application firewall: allowed $WORKER_BIN"; FW_RECORD="macos"
    else
      FIREWALL_STATUS="macOS application firewall is off - nothing changed"
    fi
  fi
  ok "$FIREWALL_STATUS"
  if [ "$DRY_RUN" = 0 ] && [ -n "$FW_RECORD" ]; then :; fi
fi

# ---------------------------------------------------------------- service ---
UNIT_KIND=""
install_systemd() {
  local mode="$SYSTEMD"
  if [ "$mode" = auto ]; then if have_root; then mode=system; else mode=user; fi; fi
  command -v systemctl >/dev/null 2>&1 || die "--systemd requested but systemctl is not available on this machine"
  if [ "$mode" = system ]; then
    local u="${SUDO_USER:-$(id -un)}"
    local unit="[Unit]
Description=Hybrid-Grid worker
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$u
ExecStart=$START_SCRIPT
Restart=on-failure
RestartSec=5
StandardOutput=append:$LOG_FILE
StandardError=append:$LOG_FILE

[Install]
WantedBy=multi-user.target
"
    if [ "$DRY_RUN" = 1 ]; then info "[dry-run] write /etc/systemd/system/$SERVICE_NAME.service (User=$u) and enable --now"; else
      printf '%s' "$unit" | as_root tee "/etc/systemd/system/$SERVICE_NAME.service" >/dev/null
      as_root systemctl daemon-reload
      as_root systemctl enable "$SERVICE_NAME" >/dev/null 2>&1
    fi
    UNIT_KIND="system"
  else
    local d="$HOME/.config/systemd/user"
    local unit="[Unit]
Description=Hybrid-Grid worker
After=network-online.target

[Service]
Type=simple
ExecStart=$START_SCRIPT
Restart=on-failure
RestartSec=5
StandardOutput=append:$LOG_FILE
StandardError=append:$LOG_FILE

[Install]
WantedBy=default.target
"
    if [ "$DRY_RUN" = 1 ]; then info "[dry-run] write $d/$SERVICE_NAME.service and enable --now"; else
      mkdir -p "$d"
      printf '%s' "$unit" >"$d/$SERVICE_NAME.service"
      systemctl --user daemon-reload || die "systemctl --user is not usable in this session (no user bus). Re-run with --systemd system, or log in via a normal session."
      systemctl --user enable "$SERVICE_NAME" >/dev/null 2>&1
      if command -v loginctl >/dev/null 2>&1; then
        as_root loginctl enable-linger "$(id -un)" 2>/dev/null || warn "could not enable lingering; the user service will only run while you are logged in (sudo loginctl enable-linger $(id -un))"
      fi
    fi
    UNIT_KIND="user"
  fi
}

PLIST="$HOME/Library/LaunchAgents/com.hybridgrid.worker.plist"
install_launchd() {
  [ "$GOOS" = darwin ] || die "--launchd is macOS only; use --systemd on Linux"
  local plist
  plist="<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<plist version=\"1.0\">
<dict>
  <key>Label</key><string>com.hybridgrid.worker</string>
  <key>ProgramArguments</key><array><string>$START_SCRIPT</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$LOG_FILE</string>
  <key>StandardErrorPath</key><string>$LOG_FILE</string>
</dict>
</plist>
"
  if [ "$DRY_RUN" = 1 ]; then info "[dry-run] write $PLIST and launchctl load"; else
    mkdir -p "$(dirname "$PLIST")"
    printf '%s' "$plist" >"$PLIST"
    plutil -lint "$PLIST" >/dev/null || die "generated plist is invalid"
  fi
  UNIT_KIND="launchd"
}

AUTOSTART="no"
if [ -n "$SYSTEMD" ] || [ "$LAUNCHD" = 1 ]; then
  step "Service"
  if [ "$GOOS" = linux ]; then
    [ "$LAUNCHD" = 1 ] && die "--launchd is macOS only"
    install_systemd
    AUTOSTART="systemd ($UNIT_KIND unit $SERVICE_NAME)"
  else
    [ -n "$SYSTEMD" ] && die "--systemd is Linux only; use --launchd on macOS"
    install_launchd
    AUTOSTART="launchd ($PLIST)"
  fi
  ok "$AUTOSTART"
fi

# saved state (after all inputs are validated)
if [ "$DRY_RUN" = 0 ]; then
  {
    printf 'COORDINATOR=%s\nWORKER_ID=%s\nADVERTISE=%s\nPORT=%s\nHTTP_PORT=%s\nMAX_PARALLEL=%s\n' \
      "$COORDINATOR" "$WORKER_ID" "$ADVERTISE" "$PORT" "$HTTP_PORT" "$MAX_PARALLEL"
    printf 'FIREWALL=%s\nUNIT=%s\nGCC_MAJOR=%s\nUPDATED=%s\n' "${FW_RECORD:-$FW_ADDED}" "${UNIT_KIND:-}" "$GCC_MAJOR" "$(date -u +%FT%TZ)"
  } >"$STATE_FILE"
fi

# ------------------------------------------------------------ start + verify ---
REGISTERED="not started (--no-start)"
if [ "$NO_START" = 1 ]; then
  step "Start skipped (--no-start)"
  info "start later with: $START_SCRIPT"
elif [ "$DRY_RUN" = 1 ]; then
  step "Starting worker"
  info "[dry-run] check coordinator reachable at $COORDINATOR"
  info "[dry-run] start the worker; wait for http://127.0.0.1:$HTTP_PORT/health and registration"
  REGISTERED="dry-run"
else
  step "Starting worker"
  tcp_reachable "$COORD_HOST" "$COORD_PORT" || die "coordinator $COORDINATOR is not reachable from this machine. Is hg-coord running and TCP $COORD_PORT open on it? Fix that and re-run (state is saved; re-running is safe)."
  ok "coordinator reachable at $COORDINATOR"
  stop_worker
  health_ok && die "something else already answers on 127.0.0.1:$HTTP_PORT (HTTP port in use). Stop it or choose another --http-port."
  [ -f "$LOG_FILE" ] && mv -f "$LOG_FILE" "$LOG_FILE.1"
  : >"$LOG_FILE"
  if [ "$UNIT_KIND" = system ]; then
    as_root systemctl restart "$SERVICE_NAME"
  elif [ "$UNIT_KIND" = user ]; then
    systemctl --user restart "$SERVICE_NAME"
  elif [ "$UNIT_KIND" = launchd ]; then
    launchctl unload "$PLIST" 2>/dev/null || true
    launchctl load -w "$PLIST" || die "launchctl load failed (no GUI session?). Run $START_SCRIPT manually or log in at the console."
  else
    if command -v setsid >/dev/null 2>&1; then
      setsid nohup "$START_SCRIPT" >>"$LOG_FILE" 2>&1 </dev/null &
    else
      nohup "$START_SCRIPT" >>"$LOG_FILE" 2>&1 </dev/null &
    fi
    echo $! >"$PID_FILE"
    disown 2>/dev/null || true
  fi
  healthy=0
  for _ in $(seq 1 90); do
    if health_ok; then healthy=1; break; fi
    sleep 0.7
  done
  if [ "$healthy" = 0 ]; then
    die "worker did not become healthy on http://127.0.0.1:$HTTP_PORT/health. Last log lines ($LOG_FILE):
$(tail -n 15 "$LOG_FILE" 2>/dev/null | sed 's/^/        /')"
  fi
  ok "worker /health answers on port $HTTP_PORT"
  reg=0
  for _ in $(seq 1 40); do
    if grep -q 'Worker registered successfully' "$LOG_FILE" 2>/dev/null; then reg=1; break; fi
    sleep 0.7
  done
  if [ "$reg" = 0 ]; then
    die "worker is up but did not register with $COORDINATOR (wrong address/token?). Log:
$(tail -n 15 "$LOG_FILE" 2>/dev/null | sed 's/^/        /')"
  fi
  ok "worker registered with the coordinator"
  REGISTERED="yes"
  hgb=""
  if [ -x "$HGBUILD_BIN" ]; then hgb="$HGBUILD_BIN"; elif command -v hgbuild >/dev/null 2>&1; then hgb="$(command -v hgbuild)"; fi
  if [ -n "$hgb" ]; then
    out="$("$hgb" -C "$COORDINATOR" workers 2>&1 || true)"
    needle="${WORKER_ID:0:17}"
    if printf '%s' "$out" | grep -qF "$needle"; then ok "hgbuild workers lists $WORKER_ID"; else warn "hgbuild workers did not list $WORKER_ID: $out"; fi
  else
    info "hgbuild not found - skipping the coordinator-side listing check."
  fi
fi

# ----------------------------------------------------------------- summary ---
printf '\n%s================================================================%s\n' "$C_GREEN" "$C_OFF"
if [ "$DRY_RUN" = 1 ]; then
  printf '%s Dry run complete - nothing was changed%s\n' "$C_GREEN" "$C_OFF"
else
  printf '%s Hybrid-Grid worker ready%s\n' "$C_GREEN" "$C_OFF"
fi
printf '%s================================================================%s\n' "$C_GREEN" "$C_OFF"
printf ' worker id     : %s\n' "$WORKER_ID"
printf ' coordinator   : %s\n' "$COORDINATOR"
printf ' advertised at : %s (gRPC), http://127.0.0.1:%s/health\n' "$ADVERTISE" "$HTTP_PORT"
printf ' compiler      : %s\n' "${GCC_VERSION_LINE:-n/a (dry run)}"
printf ' worker binary : %s %s\n' "$WORKER_BIN" "${WORKER_VERSION_TEXT:-}"
printf ' registered    : %s\n' "$REGISTERED"
printf ' firewall      : %s\n' "$FIREWALL_STATUS"
printf ' autostart     : %s\n' "$AUTOSTART"
printf ' log file      : %s\n' "$LOG_FILE"
printf '\n%s IMPORTANT: workers and clients must use the SAME gcc major version (this host: %s).%s\n' "$C_YELLOW" "${GCC_VERSION_LINE:-gcc}" "$C_OFF"
printf '   Mismatched toolchains make compiles fail on the worker (e.g. newer headers preprocessed on\n'
printf '   the client than the worker gcc understands). The coordinator is gaining a toolchain-match\n'
printf '   check that will refuse such pairs; until then verify the versions yourself.\n'
printf '\n restart   : %s\n' "$START_SCRIPT"
printf ' uninstall : %s --uninstall\n' "$0"
if [ "${#WARNINGS[@]}" -gt 0 ]; then
  printf '\n%s %d warning(s) need attention:%s\n' "$C_YELLOW" "${#WARNINGS[@]}" "$C_OFF"
  for w in "${WARNINGS[@]}"; do printf '   - %s\n' "$w"; done
fi
