# Worker setup scripts

Run one script on a fresh machine and end up with a running `hg-worker`
that is registered with your coordinator and able to compile C/C++.

| OS | Script |
|---|---|
| Windows 10/11 (Windows PowerShell 5.1+) | `setup-worker.ps1` (or `setup-worker.cmd`, a launcher that bypasses the execution policy) |
| Linux (Debian/Ubuntu, Fedora/RHEL, Arch) and macOS | `setup-worker.sh` |

## Quick start

Replace `192.168.1.10:9000` with your coordinator's gRPC address.

```powershell
# Windows (normal PowerShell or cmd; a UAC prompt appears only for the firewall step)
.\setup-worker.cmd -Coordinator 192.168.1.10:9000
```

```bash
# Linux or macOS
./setup-worker.sh --coordinator 192.168.1.10:9000
```

Put `hg-worker` (and optionally `hgbuild`) built from the same version as your
coordinator next to the script and it is used as-is. Otherwise the script
downloads the matching GitHub release and verifies its SHA-256 against
`checksums.txt`.

On a **client** machine, get the same compiler as the workers without
installing a worker:

```powershell
.\setup-worker.cmd -ToolchainOnly          # Windows: pinned WinLibs gcc, first on the user PATH
```
```bash
./setup-worker.sh --toolchain-only         # Linux/macOS: installs/validates gcc, g++, make
```

## Parameters

| PowerShell | bash | Default | Meaning |
|---|---|---|---|
| `-Coordinator host:port` | `--coordinator` | env `HG_COORDINATOR` | coordinator gRPC address (required) |
| `-WorkerId` | `--worker-id` | `worker-<hostname>` | unique worker identity |
| `-AdvertiseAddress` | `--advertise-address` | outbound IP toward the coordinator + port | address the coordinator dials back |
| `-Port` | `--port` | `50052` | worker gRPC port |
| `-HttpPort` | `--http-port` | `9090` | worker HTTP / `/health` port |
| `-MaxParallel` | `--max-parallel` | CPU count | parallel compile tasks |
| `-Token` | `--token` (env `HG_TOKEN`) | none | coordinator auth token, stored in a file only the current user can read, never printed |
| `-InstallDir` | `--install-dir` | `%LOCALAPPDATA%\HybridGrid` / `~/.local/share/hybridgrid` | where everything lives |
| `-GccVersion` | `--gcc-major N` | pin in the script / distro gcc | see "Toolchain pin" |
| `-BinaryPath` | `--binary` | next to the script, else GitHub release | `hg-worker` to install |
| `-WorkerVersion` | `--version` | `latest` | release to download when no local binary |
| `-FromSource` | `--from-source` | off | build from the source checkout (needs Go) |
| `-NoFirewall` | `--no-firewall` | off | never touch the host firewall |
| `-AllProfiles` | n/a | Private + Domain only | Windows: open rules on Public networks too |
| `-NoStart` | `--no-start` | off | install and verify, do not start |
| `-InstallService` | `--systemd [user\|system]`, `--launchd` | off | start automatically (Scheduled Task at logon / systemd unit / launchd agent) |
| `-ToolchainOnly` | `--toolchain-only` | off | only the compiler, for client machines |
| `-AddToUserPath` / `-NoUserPath` | n/a | off for workers / on for `-ToolchainOnly` | Windows: pinned gcc first on the user PATH |
| `-Uninstall` | `--uninstall` | | remove worker, rules, task/unit, install dir |
| `-WhatIf` | `--dry-run` | | print every action, change nothing |

Settings are saved in `install.json` / `install.env` in the install dir, so a
re-run (for example to upgrade) only needs the parameters you want to change.

## What gets installed, and where

**Windows** (all under `-InstallDir`, no admin needed except for the firewall):

- `toolchain\gcc-16.2.0-ucrt-r3\mingw64\bin` - the pinned WinLibs GCC (about 1.5 GB extracted)
- `bin\hg-worker.exe`, `bin\hgbuild.exe` - when available from the release/source/local binary
- `start-worker.cmd` - launcher that puts the pinned gcc **first on PATH** and runs the worker; `worker.token` (current user only) if a token was given
- `logs\worker.log` - rotated to `worker.log.1` on each start
- Windows Firewall inbound rules, group `HybridGrid Worker`, TCP 50052 and 9090, Private and Domain profiles (all profiles with `-AllProfiles`)
- with `-InstallService`: Scheduled Task `HybridGrid Worker` that starts the worker at logon (falls back to an `HKCU\...\Run` entry if task registration is denied)

**Linux / macOS**: the compiler comes from the system package manager
(`apt`, `dnf`, `pacman`; Xcode Command Line Tools on macOS) and is **not**
removed on uninstall. Everything else lives under `-install-dir`. `--systemd`
writes `/etc/systemd/system/hybridgrid-worker.service` (or a user unit),
`--launchd` writes `~/Library/LaunchAgents/com.hybridgrid.worker.plist`.
The firewall is only touched when `ufw`/`firewalld` is active (or the macOS
application firewall is on).

## Ports and firewall

The coordinator dials **into** the worker, so inbound TCP must be open:

| Port | Direction | Purpose |
|---|---|---|
| 50052 | coordinator -> worker | task dispatch (gRPC) |
| 9090 | anyone -> worker | `/health`, `/metrics` |
| 9000 | worker/client -> coordinator | registration and builds (gRPC) |

The worker is started with an explicit `--advertise-address <LAN-IP>:50052`
because advertised hostnames often do not resolve between Windows machines.
The LAN IP is detected from the route toward the coordinator; override it with
`-AdvertiseAddress` / `--advertise-address` on multi-homed hosts or when
workers sit behind NAT. On Windows, a network classified **Public** is not
covered by the default rules; set the network to Private or use `-AllProfiles`.

## Toolchain pin

Workers compile the preprocessed source the **client** produced, with the
compiler name the client sent. If the worker's gcc is older than the client's
headers (for example C23 `nullptr` from a GCC 16 header on a GCC 13 worker),
every task fails. So every worker and every client must run the same gcc.

**Windows** pins an exact build in one place, the top of `setup-worker.ps1`:

```powershell
$DefaultGccVersion = '16.2.0'
$Toolchains = @{ '16.2.0' = @{ Tag = '16.2.0posix-23.1.3-14.0.0-ucrt-r3'; Asset = '...zip'; Sha256 = '3c6930...'; Id = 'gcc-16.2.0-ucrt-r3' } }
```

This is WinLibs GCC 16.2.0, mingw-w64 14.0.0, UCRT, POSIX threads, x86_64, the
same build as `winget install BrechtSanders.WinLibs.POSIX.UCRT` version
`16.2.0-14.0.0-r3`. The script downloads it from the official WinLibs GitHub
release, refuses anything whose SHA-256 differs from the recorded hash,
extracts it into the install dir, and puts its `bin` first on the PATH **of
the worker process** (via `start-worker.cmd`). If another gcc is already on
the machine PATH, the script lists it and warns when its version differs; it
is shadowed for the worker but your interactive shells keep using it. (Chosen
over refusing, so machines that legitimately have MSYS2 or another MinGW
still work, and over editing the system PATH, which is invasive and not
deterministic.)

To change the version for the whole cluster: add a new verified entry to
`$Toolchains` (tag, asset, SHA-256 computed from the downloaded file), set
`$DefaultGccVersion`, update this section, then re-run the script on every
worker and client. The previous toolchain directory is deleted automatically.

**Linux** installs distro `gcc`/`g++`/`make` and prints the version; the
major versions of workers and clients must match. On Debian/Ubuntu,
`--gcc-major N` installs `gcc-N`/`g++-N` and pins them first on the worker
PATH through a shim directory. The coordinator is gaining a toolchain-match
check; until it lands, compare the versions printed in each setup summary.
**macOS** uses Apple clang (`gcc` is a shim for it); keep Xcode CLT versions
aligned across Macs.

## Worker binary

Order: `-BinaryPath`, then `hg-worker(.exe)` next to the script, then the
GitHub release asset `hybridgrid_<version>_<os>_<arch>.tar.gz` (`.zip` on
Windows, always amd64 there) from
`https://github.com/hybrid-grid/hybridgrid/releases`, verified against the
release `checksums.txt`, then a source build (only inside a checkout, needs
Go). Releases exist (v0.5.0 at the time of writing). A release can be older
than your coordinator; for a custom build always provide the binary next to the
script or via `-BinaryPath`.

## Uninstall

```powershell
.\setup-worker.cmd -Uninstall      # stops the worker; removes rules, task, PATH entry, install dir
```
```bash
./setup-worker.sh --uninstall      # stops the worker; removes unit, firewall rules it added, install dir
```

## Troubleshooting

- **Worker registers but never gets C/C++ tasks.** No `gcc` was on its PATH
  at start (capabilities are detected once, at start). Check the setup
  summary's gcc line, then restart the worker through `start-worker.cmd` /
  `start-worker.sh`, not a plain `hg-worker serve`.
- **Coordinator cannot reach the worker** (registers, then tasks fail or the worker
  turns unhealthy). Firewall or advertise address. From the coordinator
  machine run `Test-NetConnection <worker-ip> -Port 50052` (Windows) or
  `nc -vz <worker-ip> 50052`. Check the summary's `advertised at` line;
  override it with `-AdvertiseAddress`. Public Windows network profile: see Ports.
- **All `.c` tasks fail on one worker** with errors such as
  `'nullptr' undeclared` or unknown flags: gcc version mismatch between that
  worker and the client. Run `gcc --version` in the worker's environment
  (`start-worker.cmd` PATH on Windows) and on the client; re-run the setup
  script or `-ToolchainOnly` on the odd machine out.
- **"SHA-256 mismatch"**: the download was corrupted or intercepted and has
  been discarded. Re-run; if it persists check proxies/antivirus. Never edit
  the hash to make it pass without re-verifying the upstream file.
- **"coordinator ... is not reachable"** during setup: wrong address, coordinator
  not running, or its port 9000 blocked. Setup is safe to re-run.
- Logs: `logs\worker.log` (Windows) / `logs/worker.log` under the install dir;
  systemd: `journalctl -u hybridgrid-worker`.

## CI

`.github/workflows/worker-setup.yml` runs these scripts on Windows, Linux and
macOS runners against a coordinator built from the checkout and asserts the
pinned gcc, `/health`, `hgbuild workers`, a real `[remote]` compile, a second
(idempotent) run, and uninstall.
