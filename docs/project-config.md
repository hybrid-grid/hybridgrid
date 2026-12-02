# Project configuration (`hgbuild.yaml`)

`hgbuild.yaml` is how an application integrates Hybrid-Grid: one file in the
repository sets every `hgbuild` option and declares what to build and where the
outputs go. The whole integration is then one command:

```json
// package.json
"scripts": { "build": "hgbuild run" }
```

```bash
hgbuild init          # detect the build systems and write hgbuild.yaml
hgbuild run --list    # what can be built
hgbuild run --dry-run # the exact commands, without running them
hgbuild run           # build the default target
```

## Where hgbuild looks

Every `hgbuild` command, including the compiler wrappers that `make` or Ninja
run, reads the first of `hgbuild.yaml`, `hgbuild.yml` or `.hgbuild.yaml` found
in the working directory or a parent. Override it with
`--project-config PATH` or `HG_PROJECT_CONFIG=PATH`; `HG_PROJECT_CONFIG=off`
ignores it.

A file that exists but is invalid is an error for every command. hgbuild will not
silently build with settings other than the ones the project declares. Unknown
keys are errors too, so a typo such as `outptu:` is caught.

## Precedence

```
command-line flags  >  HG_* environment variables  >  hgbuild.yaml  >  defaults
```

`hgbuild config show` prints the effective settings and which file was used.

## Reference

```yaml
version: 1

# hgbuild's own options (every global flag has a key here).
client:
  coordinator: ${HG_COORDINATOR:-auto}  # host:port, or auto for mDNS discovery   (--coordinator)
  token: ${HG_TOKEN}                    # cluster token                            (HG_TOKEN)
  timeout: 2m                           # one coordinator request or compile       (--timeout)
  compile_timeout: 10m                  # one remote compile                       (HG_TIMEOUT)
  build_timeout: 45m                    # one Flutter/Unity build on a worker      (HG_BUILD_TIMEOUT, --build-timeout)
  rustc_timeout: 15m                    # one Rust crate on a worker               (HG_RUSTC_TIMEOUT)
  direct: true                          # sources straight to the worker           (--direct)
  fallback: true                        # compile locally if the cluster is down   (--no-fallback)
  verbose: false                        #                                          (--verbose)
  insecure: true                        #                                          (--insecure)
  tls:                                  # mutual TLS; paths are relative to this file
    cert: certs/client.pem              #                                          (--tls-cert)
    key: certs/client-key.pem           #                                          (--tls-key)
    ca: certs/ca.pem                    #                                          (--tls-ca)
  tracing:
    enabled: false                      #                                          (--tracing-enable)
    endpoint: localhost:4317
    sample_rate: 0.01

# The local compile cache.
cache:
  enabled: true                         # false = HG_NO_CACHE=1
  dir: .hgcache                         # relative to this file; default: the user cache dir   (HG_CACHE_DIR)
  max_size_mb: 10240                    # (HG_CACHE_MAX_MB)
  ttl_hours: 168                        # (HG_CACHE_TTL_HOURS)

# Exported to every target's command.
env:
  CFLAGS: -O2

default: app                            # built by `hgbuild run` with no target

targets:
  <name>:
    description: shown by --list
    type: make                          # make | ninja | cmake | wrap | cargo | tsc | flutter | unity | plugin
    dir: .                              # where it builds, relative to this file
    args: ["-j32"]                      # passed to the build tool
    env: { KEY: value }                 # added to this target's environment
    depends_on: [other]                 # built first
    output: dist                        # where finished outputs are gathered on this machine
    artifacts: ["build/app", "build/*.so"]  # globs (relative to dir) copied into output
    publish: true                       # also upload the outputs to the coordinator (dashboard download)
```

`${VAR}` is replaced from the environment and fails if `VAR` is unset, so a missing
secret does not quietly become an empty token. `${VAR:-default}` falls back to
`default`, and `$$` is a literal `$`.

### Target types

| type | runs | extra keys |
|---|---|---|
| `make` | `hgbuild make <args>` | |
| `ninja` | `hgbuild ninja <args>` | |
| `cmake` | `hgbuild wrap cmake -S . -B <build_dir> <configure_args>` (only while there is no `CMakeCache.txt`), then `hgbuild wrap cmake --build <build_dir> <args>` | `build_dir` (default `build`), `configure_args` |
| `wrap` | `hgbuild wrap <command> <args>`, for any other build tool | `command`, e.g. `[bazel, build]` |
| `cargo` | `hgbuild cargo <args>` (default `build --release`) | |
| `tsc` | `hgbuild tsc -b <project>` | `project` |
| `flutter` | `hgbuild flutter build <target> --project <project> --output <output>` | `project`, `flutter: {target: apk\|appbundle, mode, flavor, distribute_abis, abis}` |
| `unity` | `hgbuild unity build <platform> --project <project> --output <output>` | `project`, `unity: {platform, build_method, version, scripting_backend, distributed_il2cpp}` |
| `plugin` | `hgbuild build -t <builder> <project> <args>`, a worker plugin builder | `builder`, `project` |

### Outputs

- **make, ninja, cmake, wrap, cargo, tsc:** the build tool writes its outputs in
  the project as usual. List the ones you want in `artifacts`; they are copied
  into `output`, and directories are copied recursively.
- **flutter, unity, plugin:** the build runs on a worker and hgbuild writes the
  returned files straight into `output`.
- **publish:** uploads the gathered outputs to the coordinator under the run's
  build id. The dashboard's build page then offers them for download, which is
  useful in CI or for sharing a build with the team.

All targets of one `hgbuild run` share one build session (`HG_BUILD_ID`), so the
dashboard shows them as one build.

## Integration recipes

**npm / pnpm / yarn.** This speeds up native addons, C/C++, Rust, Flutter, Unity
and TypeScript project-reference builds. A web bundler (Vite, webpack,
Next.js) runs in a single process and is not distributed.

```json
"scripts": {
  "build": "hgbuild run",
  "build:android": "hgbuild run android",
  "build:ci": "hgbuild --no-fallback run app"
}
```

**Make.**

```make
release:
	hgbuild run app
```

**CI (GitHub Actions).**

```yaml
- name: Build on the farm
  env:
    HG_COORDINATOR: farm.internal:9000
    HG_TOKEN: ${{ secrets.HG_TOKEN }}
  run: hgbuild --no-fallback run app   # outputs in dist/, published to the dashboard
```

**Pass extra arguments to the tool** of the targets named on the command line:

```bash
hgbuild run app -- -j64 VERBOSE=1
```

## Example

```yaml
version: 1
client:
  coordinator: ${HG_COORDINATOR:-auto}
  token: ${HG_TOKEN:-}
cache:
  dir: .hgcache
default: app
targets:
  lib:
    type: make
    dir: lib
    args: ["-j32"]
  app:
    type: make
    dir: app
    depends_on: [lib]
    output: dist
    artifacts: ["app"]
    publish: true
  android:
    type: flutter
    project: mobile
    flutter: { target: appbundle, mode: release }
    output: dist/android
```

```
$ hgbuild run
▶ lib (make) in lib
  $ hgbuild make -j32
✓ lib in 2.7s
▶ app (make) in app
  $ hgbuild make
[artifact] app (32.7 KiB) → build-f6b816861fa508ca-1000
✓ app in 0.2s → dist (1 file(s), 32.7 KiB), published to build build-f6b816861fa508ca-1000
```
