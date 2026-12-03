---
title: Installation
description: Install Hybrid-Grid with the role-specific desktop apps, Docker images, or command-line binaries.
---

## Desktop apps (macOS, Windows and Linux)

Install the separate **Coordinator** app and **Worker** app for your platform. Their roles are fixed in each app. macOS packages cover Intel and Apple Silicon; Windows and Linux packages cover x64, ARM64 and x86.

Build desktop installers from source with Go 1.26+, Node.js and Xcode command-line tools for macOS packages:

```bash
npm --prefix internal/observability/ui/web ci
scripts/desktop/package.sh mac   # Run on macOS
scripts/desktop/package.sh win   # Builds Windows installers from macOS or Linux
scripts/desktop/package.sh linux # Builds Linux archives
```

The Coordinator and Worker packages are written under `dist/desktop/{mac,win,linux}/`. Linux desktop packages register user-session startup through XDG autostart, but do not include a native tray icon yet. macOS packages are ad hoc signed and Windows setup files are unsigned unless release signing is configured.

On Linux, extract the matching role and architecture archive to a stable directory and run its app binary:

```bash
mkdir -p ~/Applications/HybridGrid/Worker
tar -xzf dist/desktop/linux/Worker/HybridGridWorker-linux-x64.tar.gz -C ~/Applications/HybridGrid/Worker
cd ~/Applications/HybridGrid/Worker
./hg-desktop
```

Replace `Worker` with `Coordinator` on the coordinator machine. Enabling the service registers XDG autostart for the next user login. Keep the extracted directory in place while autostart is enabled.

1. Open **Hybrid-Grid Coordinator** on the machine that manages the cluster.
2. Under **Advanced**, set the gRPC port, ops HTTP port, Web Console port and cluster token. Defaults are `9000`, `8080`, `2604` and a generated token.
3. Click **Enable service**, copy the cluster token, and use **Open Web Console** to manage the cluster.
4. Open **Hybrid-Grid Worker** on each compute machine. Under **Advanced**, enter the Coordinator address as `host:port` and paste the same token.
5. Select the resource-sharing checkbox and click **Enable service**. CPU scheduling thresholds are controlled by the Coordinator in **Settings → Cluster scheduling**.

Both apps run in the background and start at user sign-in when enabled. The Worker app uses the compilers and SDKs installed for the signed-in user.

## Docker images

Build three separate images from the repository root:

```bash
docker build --target hg-coord -t hybridgrid/hg-coord:local .
docker build --target hg-worker -t hybridgrid/hg-worker:local .
docker build --target hg-dashboard -t hybridgrid/hg-dashboard:local .
```

The Worker image includes GCC, G++ and Clang for native C/C++ tasks. The dashboard runs separately from the Coordinator. See [Docker & clustering](/docs/docker-and-clustering/) for token setup, persistent data, network addresses, and a full run example. Published images are available from `ghcr.io/h3nr1-d14z/hybridgrid/` for Linux amd64 and arm64.

## CLI binaries

Download the matching binary archive from [GitHub Releases](https://github.com/h3nr1-d14z/hybridgrid/releases), then start the services:

```bash
hg-coord serve --grpc-port=9000 --http-port=8080 --token="$HG_TOKEN"
hg-worker serve --coordinator=coordinator-host:9000 --token="$HG_TOKEN" --require-lease
```

See [Quick start](/docs/quick-start/) for building from source and starting the dashboard.
