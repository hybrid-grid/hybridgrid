# Hybrid-Grid desktop

Hybrid-Grid Coordinator and Hybrid-Grid Worker are separate apps. Each
has its own tray icon, login entry and settings directory. Both can run
in the same signed-in user's session. Closing either Control Center tab
leaves its service running.

## Build installers

Install Go 1.26+, Node.js and the dashboard dependencies. macOS packaging
also uses Xcode command-line tools and must run on macOS.

```sh
npm --prefix internal/observability/ui/web ci
scripts/desktop/package.sh all
```

Each platform has a Coordinator and a Worker directory under `dist/desktop/`.

| Platform | Directories | Architectures |
| --- | --- | --- |
| macOS 13+ | `mac/Coordinator/`, `mac/Worker/` | `x64` (Intel), `arm64` (Apple Silicon) |
| Windows | `win/Coordinator/`, `win/Worker/` | `x64`, `arm64`, `x86` (32-bit) |
| Linux | `linux/Coordinator/`, `linux/Worker/` | `x64`, `arm64`, `x86` (32-bit) |

To build a subset, for example, run `scripts/desktop/package.sh win arm64 worker`.
The architecture names `amd64` and `386` are accepted aliases for `x64`
and `x86`. Use `scripts/desktop/package.sh win` to build every Windows
installer from a host without Xcode, or `scripts/desktop/package.sh linux`
to build the Linux archives.

The Windows x86 installer runs a 32-bit app. The build protocol currently
has explicit targets for x64 and ARM64, so Windows x86 workers do not
advertise a separate native x86 compile target. The Linux x86 worker is also
a 32-bit app package and does not advertise a separate native x86 target.

The default macOS signature is ad hoc for local testing. To prepare a
macOS release, set `HG_DESKTOP_CODESIGN_ID` to the Developer ID identity
and sign the nested binaries and disk image with the release
configuration before notarizing. The Windows setup program
is built unsigned. Sign it and the embedded applications in release
builds.

## Start a role

- Open the Coordinator or Worker installer for the role you want to run.
  On macOS, drag that app into Applications and open it. On Windows, use
  its Start menu shortcut after setup. On Linux, extract the role's archive
  to a stable folder and launch `./hg-desktop` from that folder.
- In **Hybrid-Grid Coordinator**, open **Advanced** to set its gRPC, ops HTTP
  and Web Console ports or replace the generated cluster token. Defaults are
  `9000`, `8080` and `2604`. Click **Enable service**. Copy its cluster token
  to provision workers. **Open Web Console** opens the desktop machine's
  dashboard over loopback.
- To contribute a worker, open **Hybrid-Grid Worker**. Under **Advanced**, set
  the coordinator address (`host:port`) and cluster token. Select the
  resource-sharing checkbox and click **Enable service**. Set the CPU thresholds from
  **Settings → Cluster scheduling** in the coordinator's Web Console.
  The worker receives that policy on its next heartbeat and runs one
  build task at a time. Its task list and usage chart come from coordinator
  telemetry.
- On Linux, enabling the service registers XDG user-session autostart. The
  browser tab can close while the service remains running; disable the service
  before moving or deleting the extracted folder. Linux packages do not yet
  include a system-tray icon.
- Use **Disable service** before uninstalling to remove login startup and
  revoke worker consent. **Quit Hybrid-Grid** in the tray stops the current
  processes on macOS and Windows and retains the enabled setting for the next
  login.

The Worker uses the compiler and SDKs installed for the current user.
Both apps start at user sign-in when enabled. Each app stores its data
under its own subdirectory of the user's HybridGrid configuration directory.
If you installed the earlier combined app, disable its service before
starting the two separate apps to free the service ports.
To build desktop packages from source, run `scripts/desktop/package.sh mac`
on macOS with Xcode command-line tools, or `scripts/desktop/package.sh win`
and `scripts/desktop/package.sh linux` on a host with Go and Node.js. The
installers and archives are written under `dist/desktop/`.
For an isolated development instance use `hg-desktop --data-dir <path> --port-offset <number>`.
