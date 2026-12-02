# Architecture Overview

## System Components

```
┌─────────────────────────────────────────────────────────────────────────────┐
│                              Hybrid-Grid Build                               │
├─────────────────────────────────────────────────────────────────────────────┤
│                                                                             │
│  ┌─────────────┐                      ┌─────────────────────────────────┐  │
│  │   hgbuild   │◄────── gRPC ────────►│          hg-coord               │  │
│  │    (CLI)    │                      │        (Coordinator)            │  │
│  └─────────────┘                      │                                 │  │
│                                       │  ┌───────────┐ ┌─────────────┐  │  │
│                                       │  │ Registry  │ │  Scheduler  │  │  │
│                                       │  │ (Workers) │ │    (P2C)    │  │  │
│                                       │  └───────────┘ └─────────────┘  │  │
│                                       │  ┌───────────┐ ┌─────────────┐  │  │
│                                       │  │  Circuit  │ │   Metrics   │  │  │
│                                       │  │ Breakers  │ │ (Prometheus)│  │  │
│                                       │  └───────────┘ └─────────────┘  │  │
│                                       │  ┌───────────┐ ┌─────────────┐  │  │
│                                       │  │ Dashboard │ │    mDNS     │  │  │
│                                       │  │(WebSocket)│ │  Discovery  │  │  │
│                                       │  └───────────┘ └─────────────┘  │  │
│                                       └───────────────┬─────────────────┘  │
│                                                       │                    │
│                         ┌─────────────────────────────┼─────────────────┐  │
│                         │                             │                 │  │
│                         ▼                             ▼                 ▼  │
│                  ┌─────────────┐              ┌─────────────┐    ┌─────────┐│
│                  │  hg-worker  │              │  hg-worker  │    │hg-worker││
│                  │             │              │             │    │         ││
│                  │ ┌─────────┐ │              │ ┌─────────┐ │    │┌───────┐││
│                  │ │ Native  │ │              │ │ Docker  │ │    ││ Both  │││
│                  │ │Executor │ │              │ │Executor │ │    ││       │││
│                  │ └─────────┘ │              │ └─────────┘ │    │└───────┘││
│                  │ ┌─────────┐ │              │ ┌─────────┐ │    │┌───────┐││
│                  │ │  Cache  │ │              │ │  Cache  │ │    ││ Cache │││
│                  │ └─────────┘ │              │ └─────────┘ │    │└───────┘││
│                  └─────────────┘              └─────────────┘    └─────────┘│
│                                                                             │
└─────────────────────────────────────────────────────────────────────────────┘
```

## Component Details

### hgbuild (CLI)

Entry point for build submissions. Acts as a drop-in replacement for `gcc`/`clang`.

**Responsibilities:**
- Parse compiler arguments
- Submit compilation tasks to coordinator
- Handle local fallback on failures
- Display build progress

### hg-coord (Coordinator)

Central orchestrator managing workers and task distribution.

**Subcomponents:**
| Component | Purpose |
|-----------|---------|
| Registry | Tracks connected workers, capabilities, health |
| Scheduler | P2C algorithm for optimal worker selection |
| Circuit Breakers | Per-worker failure isolation |
| Slow-worker detection | Routes new work around a worker running well below its usual speed |
| Metrics | Prometheus counters, gauges, histograms |
| Dashboard | Real-time WebSocket-based web UI |
| mDNS Browser | Auto-discovers workers on LAN |

### hg-worker (Worker)

Executes compilation tasks on distributed machines.

**Execution Modes:**
- **Native** - Direct gcc/clang execution
- **Docker** - Cross-compilation via dockcross images

## Communication Protocol

### gRPC Services

```protobuf
service BuildService {
  // Worker registration
  rpc Handshake(HandshakeRequest) returns (HandshakeResponse);

  // Compile source file
  rpc Compile(CompileRequest) returns (CompileResponse);

  // Health check
  rpc HealthCheck(HealthCheckRequest) returns (HealthCheckResponse);

  // Get worker status
  rpc GetWorkerStatus(GetWorkerStatusRequest) returns (GetWorkerStatusResponse);
}
```

### Message Flow

```
1. Worker Startup
   Worker ──► Coordinator: Handshake(capabilities)
   Worker ◄── Coordinator: HandshakeResponse(worker_id)

2. Heartbeat (every 10s)
   Worker ──► Coordinator: HealthCheck
   Worker ◄── Coordinator: HealthCheckResponse

3. Compilation
   CLI ──► Coordinator: Compile(source, args, target)
   Coordinator: Select worker via P2C
   Coordinator ──► Worker: Compile(source, args)
   Worker: Execute gcc/clang
   Worker ──► Coordinator: CompileResponse(object, stdout, stderr)
   Coordinator ──► CLI: CompileResponse
```

### Direct Compile (control plane / data plane split)

Since direct compile was added, the coordinator schedules C/C++ compiles but
the source no longer passes through it. `hgbuild` opens a `CompileDirect`
stream that carries only metadata; the coordinator runs its usual dispatch
loop (selection, failover, the compile error retry, quarantine, scheduler
rewards, task log) and, for each attempt, tells the client which worker to
use. The client sends the preprocessed source to that worker itself and
reports the outcome back without the object file:

```
hgbuild ──start (no source)──────────────► hg-coord
        ◄──assign {attempt, worker, lease}──
hgbuild ──Compile (.i + lease)───────────► hg-worker      (data plane)
hgbuild ──result (no object)─────────────► hg-coord
        ◄──final {attempt to keep}──────────
```

- A client that cannot reach the assigned worker (NAT, firewall) relays that
  attempt's request over the stream and the coordinator forwards it as before.
- A coordinator without `CompileDirect` is detected once; the client then uses
  the proxied `Compile` RPC.
- `hgbuild --direct=false` (or `HG_NO_DIRECT=1`) forces proxied mode.
- The coordinator signs a lease per attempt (HMAC with `--token`).
  `hg-worker --require-lease` refuses compiles without a valid lease, so only
  work the coordinator scheduled runs on the worker. It needs `--token` on
  both sides.
- The task log records each compile's `transport`: `direct`, `relay` or `proxy`.

### Direct Project Builds (content-addressed sync)

Project builds (Flutter, Unity, `tsc -b`, rustc via `hgbuild cargo`, plugin
builders) follow the same split over `BuildDirect`, and send the project by
content instead of as one archive:

```
hgbuild ──start (no sources, manifest digest)──► hg-coord
        ◄──assign {attempt, worker, lease}────────
hgbuild ──RunBuild: open {manifest, lease}─────► hg-worker   (data plane)
        ◄──need {files the store lacks}─────────
hgbuild ──chunk {sha256, 1 MiB}…────────────────►            (only those)
        ◄──result, outputs chunks…──────────────
hgbuild ──result (no outputs)──────────────────► hg-coord
        ◄──final {attempt to keep}────────────────
```

- **The worker keeps every file by sha256** in a content store
  (`--project-store-dir`, LRU-bounded by `--project-store-max-mb`), checks each
  blob's hash before accepting it, and assembles the project for a build by
  cloning from the store (APFS `clonefile`, Linux `FICLONE`, else a copy). A
  rebuild sends only the files that changed since that worker last saw the
  project; identical files are sent once.
- **Nothing is held whole in memory or in one gRPC message.** Files and outputs
  stream in 1 MiB chunks to and from disk, so neither the old 100 MiB source
  limit nor the 512 MiB message limit applies; a worker accepts projects up to
  `--max-project-mb`.
- **Caching:** the coordinator's caches (Flutter, Unity, tsc/rustc results,
  plugin builders) keep a reference to the worker holding the outputs instead
  of the bytes. A hit tells the client to fetch them from that worker
  (`FetchOutputs`); if they are gone, the client asks again with `refresh` and
  the project is built. The cache key is the manifest digest, which equals the
  content digest of the same files as an archive, so keys do not depend on
  the path the sources took.
- **Dashboard artifacts:** after a successful build the coordinator pulls the
  outputs from the worker in the background, streamed to disk.
- **Fallbacks:** a coordinator without `BuildDirect` is detected once and the
  client sends archives as before; a worker it cannot reach, or one without a
  project store, gets the attempt relayed through the coordinator as an
  archive (with the old size limit); `--direct=false` forces archives.
- With `--require-lease`, `RunBuild` and `FetchOutputs` need the coordinator's
  lease too.
- Output and cache directories inside the project are left out of the
  manifest, so a rebuild does not send the previous build's outputs as sources.

## Scheduling Algorithm

### Power of Two Choices (P2C)

1. Randomly select 2 workers from eligible pool
2. Score each worker based on weighted factors
3. Choose worker with higher score

**Scoring Formula:**
```
score = 0
score += 50  if native_arch_match
score += 25  if cross_compile_capable
score += 10  * cpu_cores
score += 5   * ram_gb
score -= 15  * active_tasks
score -= 0.5 * latency_ms
score += 20  if lan_source
```

## Resilience Patterns

### Circuit Breaker States

```
     ┌───────────────────────────────────────┐
     │                                       │
     ▼                                       │
┌─────────┐  failure_rate > 60%  ┌──────────┐
│ CLOSED  │─────────────────────►│   OPEN   │
└────┬────┘                      └────┬─────┘
     │                                │
     │ success                        │ timeout (30s)
     │                                │
     ▼                                ▼
┌─────────┐  success            ┌──────────┐
│ CLOSED  │◄────────────────────│HALF_OPEN │
└─────────┘                     └────┬─────┘
                                     │
                                     │ failure
                                     ▼
                                ┌──────────┐
                                │   OPEN   │
                                └──────────┘
```

### Slow Workers

A circuit breaker reacts to workers that fail. A worker that still answers
but has become slow (its owner started a heavy job, it is swapping or
throttled) is handled by `internal/coordinator/slowness`:

- Each completed compile is scored as its compile time over the cluster's
  median for compiles of the same size (sizes within a factor of two).
- Per worker, a fast EWMA of that score tracks its current speed and a slow
  EWMA its usual speed. The worker is slow while current / usual reaches
  `--slow-ratio` (default 3, `0` disables). A machine that is always slower
  is not slow in this sense: weighing capacity is the scheduler's job.
- An attempt abandoned after far longer than comparable compiles (timed
  out, or its client gave up) and a project build that hit its timeout also
  count as slowness.
- New work avoids slow workers whichever `--scheduler` runs, and project
  builds avoid them too. The avoidance is soft: if only slow workers can
  take a task, one of them gets it. A slow worker gets work again after a
  minute without new evidence, and its next results clear or renew the
  verdict.
- The task log records `expected_compile_ms`, `worker_slow_factor` and
  `worker_slow` for tuning.

The approach follows the straggler literature: judge a task against its
normal duration rather than a fixed timeout (LATE, OSDI'08; Mantri,
OSDI'10) and avoid struggling nodes rather than piling work on them
(Wrangler, SoCC'14).

### Hedged Compiles

Avoiding slow workers helps the next task; a compile already stuck on one
is hedged (Dean & Barroso, "The Tail at Scale", CACM 2013):

- Each direct-compile assignment carries `hedge_after_ms`:
  `--hedge-factor` (default 3, `0` disables) × the p90 of comparable
  compiles, plus 2 s for upload, queueing and download. An assignment to a
  worker already known to be slow hedges after the 2 s alone. With no
  trusted reference (or `--slow-ratio 0`) there is no hedging.
- When the worker has not answered by then, `hgbuild` also compiles the
  same preprocessed unit locally. The first good result wins and the other
  run is cancelled. A local compile error does not win: the worker's
  verdict is awaited.
- A local win is reported to the coordinator as the attempt being
  cancelled (`hedged: compiled locally first`): no failover, no retry, and
  the scheduler's reward and the slow-worker detector count it against the
  worker.
- Local hedges are bounded across `hgbuild` processes (`make -j` starts
  one per compile) by lock files in `<cache dir>/hedge`: at most a quarter
  of the cores. Without a free slot the worker is left to finish. Windows
  does not hedge yet.

### Stalled Project Builds

Flutter and Unity builds run for minutes, so neither the compile reference
nor hedging fits them. Their worker watches them instead
(`internal/worker/progress`):

- Progress is output (stdout/stderr, and Unity's `-logFile`) or CPU use of
  the build's process tree (at least 5% of a core over 10 s). A slow but
  working build always shows one of them; a frozen one (deadlock, a dead
  network peer, a stopped process) shows neither.
- After `--build-stall-timeout` (default 5m, `0` disables) without
  progress, the worker stops the build and answers Unavailable tagged
  `[BUILD_STALLED]` (`internal/grpc/giveback`). Build failover re-runs it on
  another worker. The coordinator does not mark the worker unhealthy or
  count it against its circuit (it is alive), but marks it slow.

### Worker CPU Limits on Shared Machines

Run a worker with `hg-worker serve --limit-usage 80` to protect CPU capacity
for other programs on the machine. The limit is a percentage of the whole
machine's CPU. The worker estimates other programs' usage by subtracting
observed CPU time from its own process tree, then smooths the readings.
The estimate can include Docker containers, detached daemons and processes
that exit between samples. The guard is disabled by default.

At the limit the worker refuses new compiles and builds. It resumes
below `--resume-usage`, which defaults to 15 percentage points below the
limit, with a floor of half the limit. For an 80% limit the resume
threshold is 65%. A Flutter or Unity build already running is given back
if the worker stays busy for `--yield-after` (default 2m, `0` disables
give-backs for running builds). The coordinator can rerun it elsewhere
and keeps the original worker healthy.

The coordinator prefers other workers when it has a recent busy report.
Reports expire after 15 seconds. With `--usage-interval 0` the worker
still samples CPU and enforces the limit locally.

Hybrid-LinUCB's full feature set includes the reported share of CPU used
by other programs. The feature layout has changed from 12 to 13 values,
so previously saved full-feature state needs to be retrained.

Use **Settings → Cluster scheduling** in the dashboard to apply these
thresholds and the yield delay to running workers. Workers pick up the
cluster policy on their next heartbeat. Turning off the cluster policy
restores each worker's local flags. The same panel changes the scheduler
for new compile dispatches. A coordinator with a data directory saves
these settings in its database and restores them when it starts.

### Retry with Exponential Backoff

```
Attempt 1: immediate
Attempt 2: 100ms delay
Attempt 3: 200ms delay
Attempt 4: 400ms delay (give up after max_retries)
```

### Local Fallback

When all remote workers fail:
1. Check if fallback is enabled
2. Execute compilation locally
3. Report fallback metrics

## Caching

### Content-Addressable Store

```
Cache Key = xxhash64(compiler + args + source_hash)

~/.hybridgrid/cache/
├── ab/
│   └── ab1234567890abcd.o
├── cd/
│   └── cd9876543210fedc.o
└── ...
```

### Cache Flow

```
1. CLI preprocesses the source and computes the cache key from the preprocessed text, compiler identity, flags and target arch
2. Check local cache
3. If hit → return cached object
4. If miss → send to coordinator
5. Coordinator checks distributed cache
6. If miss → compile on worker
7. Store result in cache
8. Return object
```

## Directory Structure

```
hybridgrid/
├── cmd/
│   ├── hg-coord/          # Coordinator binary
│   ├── hg-worker/         # Worker binary
│   └── hgbuild/           # CLI binary
├── internal/
│   ├── cache/             # Content-addressable cache
│   ├── capability/        # Hardware detection
│   ├── cli/               # CLI components
│   ├── compiler/          # GCC/Clang parser
│   ├── config/            # Configuration loading
│   ├── coordinator/
│   │   ├── metrics/       # Prometheus metrics
│   │   ├── registry/      # Worker registry
│   │   ├── resilience/    # Circuit breaker, retry
│   │   ├── scheduler/     # P2C scheduler
│   │   ├── slowness/      # Slow-worker detection
│   │   └── server/        # gRPC server
│   ├── discovery/
│   │   └── mdns/          # mDNS discovery
│   ├── grpc/
│   │   ├── client/        # gRPC client
│   │   └── server/        # gRPC server utils
│   ├── observability/
│   │   ├── dashboard/     # Web dashboard
│   │   └── metrics/       # Metrics helpers
│   ├── security/
│   │   ├── auth/          # Token authentication
│   │   ├── tls/           # TLS configuration
│   │   └── validation/    # Input validation
│   └── worker/
│       ├── executor/      # Native/Docker executors
│       └── server/        # Worker gRPC server
├── proto/                 # Protobuf definitions
├── gen/go/                # Generated Go code
├── test/                  # Integration tests
└── docs/                  # Documentation
```
