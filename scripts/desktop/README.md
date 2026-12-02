# Hybrid-Grid desktop

The Control Center manages one role in the signed-in user's session.
The tray stays open after the browser tab closes. An enabled role starts
again at login and its background processes restart on failure.

## Build installers

Install Go 1.26+, Node.js and the dashboard dependencies. macOS packaging
also uses Xcode command-line tools and must run on macOS.

```sh
npm --prefix internal/observability/ui/web ci
scripts/desktop/package.sh darwin arm64
scripts/desktop/package.sh windows amd64
```

The installers are written to `dist/desktop/`. Both platforms also accept
the other architecture. The default macOS signature is ad hoc for local
testing. To prepare a macOS release, set `HG_DESKTOP_CODESIGN_ID` to the
Developer ID identity and sign the nested binaries and disk image with
the release configuration before notarizing. The Windows setup program
is built unsigned. Sign it and the embedded applications in release
builds.

## Start a role

- On macOS, open the DMG, drag **Hybrid-Grid** into Applications and open it.
  On Windows, open the setup EXE and use the **Hybrid-Grid** Start menu
  shortcut on subsequent launches.
- To start a coordinator, choose **Coordinator** and **Enable service**.
  Copy its cluster token to provision workers. **Open Web Console**
  opens the desktop machine's dashboard over loopback.
- To contribute a worker, choose **Worker** on the other machine, enter
  the coordinator address and cluster token, select the resource-sharing
  checkbox and click **Enable service**. Set the CPU thresholds from
  **Settings → Cluster scheduling** in the coordinator's Web Console.
  The worker receives that policy on its next heartbeat and runs one
  build task at a time. Its task list and usage chart come from coordinator
  telemetry.
- Use **Disable service** before uninstalling to remove login startup and
  revoke worker consent. **Quit Hybrid-Grid** in the tray stops the current
  processes and retains the enabled setting for the next login.

The desktop package uses the compiler and SDKs installed for the current
user. Both roles use per-user login startup. Coordinator data and worker
preferences live under the user's HybridGrid configuration directory.
The coordinator uses gRPC port 9000 and the local dashboard uses 8081.
For an isolated development instance use `hg-desktop --data-dir <path> --port-offset <number>`.
