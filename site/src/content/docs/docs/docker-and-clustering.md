---
title: Docker & clustering
description: Running the fleet in Docker Compose, scaling workers, and what to know before moving to Kubernetes.
---

## Docker Compose (LAN/dev)

The repository builds Coordinator, Worker and dashboard as separate images.
The dashboard runs separately from the Coordinator and its host port is
`2604` in the example below.

Build the service images locally from the repository root:

```bash
docker build --target hg-coord -t hybridgrid/hg-coord:local .
docker build --target hg-worker -t hybridgrid/hg-worker:local .
docker build --target hg-dashboard -t hybridgrid/hg-dashboard:local .
```

The Worker image includes GCC, G++ and Clang for native C/C++ work. The
optional Docker executor requires access to a Docker daemon; mounting the host
socket grants the Worker control over that daemon. The dashboard is a separate
HTTP service and connects to the Coordinator's gRPC port using its token.

Run all three services on one Docker network with a shared token and persistent Coordinator data:

```bash
export HG_TOKEN="$(openssl rand -hex 32)"
docker network create hybridgrid

docker run -d --name hg-coord --network hybridgrid \
  -p 9000:9000 -p 8080:8080 \
  -v hg-coord-data:/home/hybridgrid/.cache/hybridgrid \
  ghcr.io/h3nr1-d14z/hybridgrid/hg-coord:latest \
  serve --grpc-port=9000 --http-port=8080 --token="$HG_TOKEN"

docker run -d --name hg-worker --network hybridgrid \
  -p 50052:50052 -p 9090:9090 \
  ghcr.io/h3nr1-d14z/hybridgrid/hg-worker:latest \
  serve --coordinator=hg-coord:9000 --token="$HG_TOKEN" --require-lease \
  --advertise-address=hg-worker:50052

docker run -d --name hg-dashboard --network hybridgrid \
  -p 2604:8081 \
  ghcr.io/h3nr1-d14z/hybridgrid/hg-dashboard:latest \
  serve --listen-host=0.0.0.0 --port=8081 \
  --coordinator=hg-coord:9000 --coordinator-token="$HG_TOKEN" --insecure
```

Open `http://localhost:2604`. A Worker container must advertise an address
that the Coordinator can dial back to. `hg-worker:50052` works on this
network; for another host, publish the Worker gRPC port and advertise a
routable address. Persist Coordinator data with the named volume shown above.

```bash
docker compose up -d --scale worker=3
```

Brings up `coordinator` (ports 9000 gRPC, 8080 HTTP), `dashboard` (host port
2604, container port 8081), and
3 `worker` replicas on a private bridge network, coordinator address wired as
`coordinator:9000` via Compose's internal DNS. Scale further at any time:

```bash
docker compose up -d --scale worker=8
```

Each container gets its own hostname, which sidesteps the worker-ID
collision described below — this is the easy way to see a multi-worker
cluster without touching a second physical machine.

This Compose file is a local development demo. Configure a token, persistent
volume and routable worker advertise address before using the services across
hosts or outside a trusted network.

For Flutter, use the separate `docker-compose.flutter.yml` (a Flutter-capable
worker image is much larger and not something you want in the default dev
stack).

## Moving to a real multi-machine cluster / Kubernetes

mDNS auto-discovery only works within one LAN broadcast domain — it will
**not** work across Kubernetes pods or routed networks. For anything beyond
Docker Compose on one host:

- Point workers at the coordinator explicitly:
  `--coordinator=hg-coord.namespace.svc.cluster.local:9000` (or `HG_COORDINATOR`).
- Set `--advertise-address` on each worker to something the coordinator can
  dial back into — the coordinator calls workers back to dispatch tasks, it's
  not request/response-only. In Kubernetes, that's typically the pod IP via
  the downward API.
- Turn on `--token` (shared secret) and TLS/mTLS once you're off a trusted
  LAN — see [Configuration](/docs/configuration/).
- No Kubernetes manifests ship in the repo yet — only `docker-compose.yml`.
  You'll need to write a `Deployment`/`Service` for `hg-coord` and a
  `Deployment`/`StatefulSet` for `hg-worker` yourself.

## Multiple workers on one host need `--worker-id`

`hg-worker` defaults its ID to `worker-<hostname>` — hostname only, no port
or PID suffix. Two `hg-worker` processes on the **same machine** (different
`--port`, not in separate containers) must each be given a distinct
`--worker-id`; otherwise they silently overwrite each other's registry entry
on the coordinator instead of showing up as two workers.

```bash
hg-worker serve --coordinator=localhost:9000 --port 50052 --worker-id=worker-a
hg-worker serve --coordinator=localhost:9000 --port 50053 --worker-id=worker-b
```

Containers/pods each get their own hostname and aren't affected.
