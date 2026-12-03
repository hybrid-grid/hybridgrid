# Installation Guide

## Choose an installation

- **Desktop app** for a Coordinator or Worker with a tray icon and settings UI on macOS or Windows.
- **Docker images** for headless services and Linux/container deployments.
- **CLI binaries** for Linux hosts or scripted deployments.

The Coordinator accepts build requests and schedules work. Workers connect to its gRPC address (default `:9000`). The Coordinator's ops HTTP port defaults to `8080`. The standalone Web Console is a separate `hg-dashboard` service; desktop Coordinator bundles it on `127.0.0.1:2604`.

## Desktop apps (macOS and Windows)

Use the **Coordinator** or **Worker** package for your platform. The apps are separate and their role cannot be changed in settings. macOS packages support Intel and Apple Silicon; Windows and Linux packages support x64, ARM64 and x86.

To build desktop installers from source, install Go 1.26+, Node.js and (for macOS packages) Xcode command-line tools, then run:

```bash
npm --prefix internal/observability/ui/web ci
scripts/desktop/package.sh mac   # Run on macOS; produces Intel and Apple Silicon DMGs
scripts/desktop/package.sh win   # Produces Windows x64, ARM64 and x86 setup files
scripts/desktop/package.sh linux # Produces Linux x64, ARM64 and x86 archives
```

The role-specific packages are written under `dist/desktop/{mac,win,linux}/`. Linux archives contain separate Coordinator and Worker apps and register user-session autostart through XDG. They do not include a native system-tray icon yet. macOS packages use ad hoc signing and Windows setup files are unsigned unless release signing is configured.

On Linux, extract the right role and architecture archive to a stable folder and launch the app binary:

```bash
mkdir -p ~/Applications/HybridGrid/Worker
tar -xzf dist/desktop/linux/Worker/HybridGridWorker-linux-x64.tar.gz -C ~/Applications/HybridGrid/Worker
cd ~/Applications/HybridGrid/Worker
./hg-desktop
```

Replace `Worker` with `Coordinator` when setting up the coordinator machine. Enabling the service adds an XDG autostart entry for the next login. Keep the extracted folder in place while autostart is enabled.

1. Install and open **Hybrid-Grid Coordinator** on the machine that will manage the cluster.
2. Select **Advanced** to set its gRPC, ops HTTP and Web Console ports or replace the generated cluster token. Defaults are `9000`, `8080` and `2604`.
3. Click **Enable service**. Copy the token shown in the Coordinator window and open **Web Console** to manage workers and scheduling.
4. On each machine that contributes compute, open **Hybrid-Grid Worker**. Under **Advanced**, enter the Coordinator host and gRPC port (for example `192.168.1.20:9000`) and the same cluster token.
5. Select the resource-sharing checkbox and click **Enable service**. Set CPU thresholds in **Web Console → Settings → Cluster scheduling**; the Coordinator owns that policy.

Both services run in the background and start at user sign-in when enabled. The Worker uses the compilers and SDKs installed for the signed-in user.

## Installation Methods

### 1. Pre-built Binaries

Download the latest release for your platform:

**Linux (amd64)**
```bash
curl -sSL https://github.com/h3nr1-d14z/hybridgrid/releases/latest/download/hybridgrid_linux_amd64.tar.gz | tar xz
sudo mv hg-coord hg-worker hgbuild /usr/local/bin/
```

**Linux (arm64)**
```bash
curl -sSL https://github.com/h3nr1-d14z/hybridgrid/releases/latest/download/hybridgrid_linux_arm64.tar.gz | tar xz
sudo mv hg-coord hg-worker hgbuild /usr/local/bin/
```

**macOS (Intel)**
```bash
curl -sSL https://github.com/h3nr1-d14z/hybridgrid/releases/latest/download/hybridgrid_darwin_amd64.tar.gz | tar xz
sudo mv hg-coord hg-worker hgbuild /usr/local/bin/
```

**macOS (Apple Silicon)**
```bash
curl -sSL https://github.com/h3nr1-d14z/hybridgrid/releases/latest/download/hybridgrid_darwin_arm64.tar.gz | tar xz
sudo mv hg-coord hg-worker hgbuild /usr/local/bin/
```

**Windows**
Download `hybridgrid_windows_amd64.zip` from releases and extract to your PATH.

### 1b. One-Command Worker Setup

On a fresh Windows, Linux or macOS worker machine, `scripts/worker-setup/setup-worker.ps1` (Windows) or
`setup-worker.sh` installs a pinned compiler toolchain, opens the worker ports and starts a registered worker.
See [scripts/worker-setup/README.md](../scripts/worker-setup/README.md).

### 2. Docker images (CLI deployment)

Build the separate service images from the repository root, or pull the published multi-architecture images:

```bash
docker build --target hg-coord -t hybridgrid/hg-coord:local .
docker build --target hg-worker -t hybridgrid/hg-worker:local .
docker build --target hg-dashboard -t hybridgrid/hg-dashboard:local .

# Or pull images published for Linux amd64 and arm64
docker pull ghcr.io/h3nr1-d14z/hybridgrid/hg-coord:latest
docker pull ghcr.io/h3nr1-d14z/hybridgrid/hg-worker:latest
docker pull ghcr.io/h3nr1-d14z/hybridgrid/hg-dashboard:latest
```

For a standalone Docker deployment, put the Coordinator, Worker and dashboard on one Docker network. Use the same token on all clients and keep Coordinator data in a named volume:

```bash
export HG_TOKEN="$(openssl rand -hex 32)"
docker network create hybridgrid

docker run -d --name hg-coord --network hybridgrid \
  -p 9000:9000 -p 8080:8080 \
  -v hg-coord-data:/home/hybridgrid/.cache/hybridgrid \
  ghcr.io/h3nr1-d14z/hybridgrid/hg-coord:latest \
  serve --grpc-port=9000 --http-port=8080 --token="$HG_TOKEN"

# This image includes GCC, G++ and Clang for native C/C++ tasks.
# Docker socket access is only needed for Docker cross-compilation.
docker run -d --name hg-worker --network hybridgrid \
  -p 50052:50052 -p 9090:9090 \
  ghcr.io/h3nr1-d14z/hybridgrid/hg-worker:latest \
  serve --coordinator=hg-coord:9000 --token="$HG_TOKEN" --require-lease \
  --advertise-address=hg-worker:50052

# Dashboard is a separate service. Host port 2604 maps to container port 8081.
docker run -d --name hg-dashboard --network hybridgrid \
  -p 2604:8081 \
  ghcr.io/h3nr1-d14z/hybridgrid/hg-dashboard:latest \
  serve --listen-host=0.0.0.0 --port=8081 \
  --coordinator=hg-coord:9000 --coordinator-token="$HG_TOKEN" --insecure
```

Open `http://localhost:2604`. A Worker in Docker must advertise an address the Coordinator can dial back to; `hg-worker:50052` works for containers on this shared network. For workers on another host, use an address reachable from that host and publish the worker gRPC port. The optional Docker executor needs the host Docker daemon and socket; mounting `/var/run/docker.sock` gives the worker control over that Docker daemon.

To build a multi-architecture image, use `docker buildx build --platform linux/amd64,linux/arm64 --target hg-worker -t <tag> --push .` and repeat with `--target hg-coord` or `--target hg-dashboard`. The release workflow builds and publishes Linux amd64 and arm64 images.

### 3. Docker Compose (local demo)

```bash
git clone https://github.com/h3nr1-d14z/hybridgrid.git
cd hybridgrid
docker compose up -d --scale worker=3
```

The Compose file is intended for a local demo. For persistent or multi-host use, use the separate images above with a shared token and routable worker advertise addresses.

### 4. From Source

```bash
# Clone
git clone https://github.com/h3nr1-d14z/hybridgrid.git
cd hybridgrid

# Build all binaries
go build -o bin/hg-coord ./cmd/hg-coord
go build -o bin/hg-worker ./cmd/hg-worker
go build -o bin/hgbuild ./cmd/hgbuild

# Install
sudo cp bin/* /usr/local/bin/
```

## Post-Installation

### Verify Installation

```bash
hg-coord --version
hg-worker --version
hgbuild --version
```

### Create Config Directory

```bash
mkdir -p ~/.hybridgrid
```

### Start Services

**Option A: Systemd (Linux)**

Create `/etc/systemd/system/hg-coord.service`:
```ini
[Unit]
Description=Hybrid-Grid Coordinator
After=network.target

[Service]
Type=simple
User=hybridgrid
ExecStart=/usr/local/bin/hg-coord serve
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl enable --now hg-coord
```

**Option B: Manual**

```bash
# Terminal 1: Start coordinator
hg-coord serve

# Terminal 2: Start worker
hg-worker serve --coordinator=localhost:9000
```

## Network Configuration

### Firewall Rules

Open these ports:
- **9000/tcp** - Coordinator gRPC (required)
- **8080/tcp** - Coordinator HTTP/Dashboard (optional)
- **50052/tcp** - Worker gRPC (internal)
- **9090/tcp** - Worker metrics (optional)
- **5353/udp** - mDNS discovery (LAN only)

### mDNS Discovery

For automatic LAN discovery, ensure:
1. Workers and coordinator are on the same subnet
2. Multicast traffic is allowed (UDP 5353)
3. No IGMP snooping blocking mDNS

## Next Steps

- [Configuration Reference](configuration.md) - Customize settings
- [Architecture Overview](architecture.md) - Understand the system
