# Configuration Reference

Hybrid-Grid uses YAML configuration files and environment variables.

## Config File Locations

1. `./hybridgrid.yaml` (current directory)
2. `~/.hybridgrid/config.yaml`
3. `/etc/hybridgrid/config.yaml`

## Environment Variables

All config options can be set via environment variables with `HG_` prefix:
- `HG_GRPC_PORT=9000`
- `HG_HTTP_PORT=8080`
- `HG_LOG_LEVEL=debug`

## Full Configuration

```yaml
# =============================================================================
# Coordinator Settings (hg-coord)
# =============================================================================
coordinator:
  # gRPC server port for worker connections
  grpc_port: 9000

  # HTTP server port for ops endpoints (/health, /metrics, /log-level).
  # NOTE: the web dashboard is no longer served here — it runs as the
  # standalone hg-dashboard binary (see "Dashboard" below).
  http_port: 8080

  # Time before marking inactive workers as dead
  heartbeat_ttl: 30s

  # Maximum concurrent tasks to accept
  max_concurrent_tasks: 1000

# =============================================================================
# Worker Settings (hg-worker)
# =============================================================================
worker:
  # gRPC server port
  grpc_port: 50052

  # HTTP server port for metrics
  http_port: 9090

  # Coordinator address to connect to
  coordinator: "localhost:9000"

  # Maximum parallel compilation tasks
  max_concurrent_tasks: 4

  # Compilation timeout
  task_timeout: 5m

  # Worker capabilities (auto-detected if not set)
  capabilities:
    architectures: ["amd64", "arm64"]
    compilers: ["gcc", "clang"]
    docker_available: true

# =============================================================================
# Cache Settings
# =============================================================================
cache:
  # Enable/disable caching
  enabled: true

  # Cache directory
  dir: ~/.hybridgrid/cache

  # Maximum cache size in GB
  max_size_gb: 10

  # Cache eviction policy: "lru" or "fifo"
  eviction_policy: lru

# =============================================================================
# Discovery Settings
# =============================================================================
discovery:
  # mDNS discovery (LAN)
  mdns:
    enabled: true
    service_name: "_hybridgrid._tcp"
    domain: "local."

  # WAN registry (future)
  wan:
    enabled: false
    registry_url: ""

# =============================================================================
# Scheduler Settings
# =============================================================================
scheduler:
  # Algorithm: "p2c" (Power of Two Choices) or "least-loaded"
  algorithm: p2c

  # P2C scoring weights
  weights:
    native_arch_match: 50
    cross_compile_capable: 25
    per_cpu_core: 10
    per_gb_ram: 5
    per_active_task: -15
    per_ms_latency: -0.5
    lan_source: 20

# =============================================================================
# Resilience Settings
# =============================================================================
resilience:
  # Circuit breaker
  circuit_breaker:
    # Requests before evaluating circuit state
    request_threshold: 10
    # Failure rate to open circuit (0.0-1.0)
    failure_rate_threshold: 0.6
    # Time circuit stays open before half-open
    open_timeout: 30s

  # Retry policy
  retry:
    max_retries: 3
    initial_interval: 100ms
    max_interval: 5s
    multiplier: 2.0

  # Local fallback
  fallback:
    enabled: true
    compilers: ["gcc", "clang"]

# =============================================================================
# TLS/Security Settings
# =============================================================================
tls:
  # Enable TLS for gRPC connections
  enabled: false

  # Server certificate
  cert_file: /etc/hybridgrid/server.crt

  # Server private key
  key_file: /etc/hybridgrid/server.key

  # CA certificate for mTLS
  ca_file: /etc/hybridgrid/ca.crt

  # Require client certificates (mTLS)
  require_client_cert: false

# =============================================================================
# Authentication Settings
# =============================================================================
auth:
  # Enable token-based authentication
  enabled: false

  # Shared secret token
  token: ""

  # Token file (alternative to inline token)
  token_file: /etc/hybridgrid/token

# =============================================================================
# Logging Settings
# =============================================================================
logging:
  # Log level: debug, info, warn, error
  level: info

  # Output format: json, console
  format: console

  # Log file (empty for stdout)
  file: ""

# =============================================================================
# Metrics Settings
# =============================================================================
metrics:
  # Enable Prometheus metrics
  enabled: true

  # Metrics endpoint path
```

## Dashboard (hg-dashboard)

The web dashboard is a standalone binary that serves the SPA, the REST
API (`/api/v1/*`), and the browser WebSocket (`/ws`). It is read-only
over the coordinator's gRPC `TelemetryService` and makes no build-plane
calls.

```bash
# Run standalone (default :8080)
hg-dashboard serve --coordinator=localhost:9000

# Plain-text coordinator link (no TLS on coordinator gRPC)
hg-dashboard serve --coordinator=localhost:9000 --insecure

# Publish on a different host port; pass an auth token
hg-dashboard serve --port=8081 --coordinator=coord:9000 \
  --coordinator-token="$HG_TOKEN" --insecure
```

| Flag | Default | Description |
|------|---------|-------------|
| `--port` | `8080` | HTTP port the dashboard listens on (compose publishes it as host `:8081`) |
| `--coordinator` | `localhost:9000` | Coordinator gRPC address (TelemetryService) |
| `--coordinator-token` | `""` | Auth token forwarded as `auth_token` on every TelemetryService call; required when the coordinator enforces auth |
| `--insecure` | `false` | Use a plaintext coordinator gRPC link (no TLS); mirror this with the coordinator's TLS config. Without it, `hg-dashboard` expects coordinator TLS like `hgbuild` does |
| `--allowed-origins` | `""` | Extra browser origins allowed to open the `/ws` WebSocket, comma-separated or repeated (e.g. `http://localhost:5173`). Same-origin pages and clients that send no `Origin` header are always allowed; `*` allows any origin. Needed when a reverse proxy rewrites `Host` or the UI is served from a different origin |

> When the coordinator runs without TLS (e.g. local/compose setups), pass `--insecure`.
> In compose, open the dashboard at `http://localhost:8081`.

### Standalone frontend container

The React SPA can also run as an independent static container. It reverse-proxies its same-origin `/api/*` and `/ws` requests to an `hg-dashboard` HTTP backend selected when the container starts:

```bash
docker build --target hg-dashboard-web -t hybridgrid-dashboard-web .

docker run --rm -p 3000:8080 \
  -e API_BACKEND_URL=http://host.docker.internal:8081 \
  hybridgrid-dashboard-web
```

| Environment variable | Default | Description |
|----------------------|---------|-------------|
| `API_BACKEND_URL` | `http://hg-dashboard:8081` | HTTP(S) origin of `hg-dashboard`, without a path. It must be reachable from inside the frontend container. |

Do not point `API_BACKEND_URL` at coordinator gRPC (`:9000`): the frontend needs the REST and WebSocket endpoints served by `hg-dashboard`. When that backend runs directly on a Linux host, add `--add-host=host.docker.internal:host-gateway` to the `docker run` command.

## CLI Flags

All configuration can be overridden via command-line flags:

```bash
# Coordinator
hg-coord serve \
  --grpc-port=9000 \
  --http-port=8080 \
  --heartbeat-ttl=30s \
  --scheduler=hybrid-linucb \
  --data-dir=/var/lib/hybridgrid \
  --rtt-probe-interval=5s \
  --log-level=debug
# --rtt-probe-interval: how often the coordinator times a HealthCheck to each
# worker; the smoothed round-trip time feeds p2c's latency penalty and the
# LinUCB family's feature [8], and is logged per candidate (rtt_ms). 0 disables.
# --data-dir holds coord.db, the coordinator database (empty disables it).
# A learning scheduler (linucb, hybrid-linucb[-d], ewma, epsilon-greedy, heft,
# icecc-fastest) keeps what it learned there across restarts: it is restored
# at start, saved every 30s while it changes and on shutdown. A state learned
# under another feature layout or discount scheme is ignored (cold start).
# --persist-learner=false starts the learner cold every time, as the
# benchmark script does for its randomized block design.

# Worker
hg-worker serve \
  --grpc-port=50052 \
  --http-port=9090 \
  --coordinator=localhost:9000 \
  --max-tasks=4 \
  --capability-refresh=2m \
  --token=$TOKEN --require-lease \
  --project-store-dir=/var/cache/hybridgrid/projects \
  --project-store-max-mb=20480 \
  --max-project-mb=10240
# --capability-refresh re-detects toolchains (0 disables); --require-lease only
# runs compiles the coordinator scheduled on this worker (needs --token)
# --project-store-dir keeps the files of direct project builds (Flutter, Unity,
# tsc, rustc, plugin builders) by content, so a rebuild receives only changed
# files; empty disables direct project builds (clients send archives through
# the coordinator). Each worker needs its own directory: it is locked, and a
# second worker on the same machine falls back to archives with a warning.
# --project-store-max-mb bounds it (LRU); --max-project-mb bounds one project.

# Client: sources go straight to the scheduled worker by default
hgbuild --direct=false make -j8   # route them through the coordinator instead

# hg-dashboard (standalone web UI)
hg-dashboard serve \
  --port=8081 \
  --coordinator=localhost:9000 \
  --coordinator-token="${HG_TOKEN:-}" \
  --insecure

# CLI
hgbuild build \
  --coordinator=localhost:9000 \
  --timeout=5m \
  -- gcc -c main.c -o main.o
```

## Precedence

Configuration is loaded in this order (later overrides earlier):
1. Default values
2. Config file
3. Environment variables
4. CLI flags
