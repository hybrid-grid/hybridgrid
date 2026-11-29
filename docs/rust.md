# Rust Builds

`hgbuild cargo` runs cargo with hgbuild as `RUSTC_WRAPPER`. Library crates,
including dependencies from crates.io, compile on workers. Everything that
must run or link on your machine stays local.

```bash
hgbuild cargo build --release
hgbuild cargo build -j 64
HG_RUST_VERBOSE=1 hgbuild cargo build   # where each crate compiled, and why
```

Setting `RUSTC_WRAPPER=hgbuild` yourself works too. `hgbuild cargo` also
resolves the coordinator once and, unless you pass `-j` or set
`CARGO_BUILD_JOBS`, raises cargo's job limit to twice the local core count
so more crates are in flight than this machine has cores.

## What compiles where

| Invocation | Where |
|------------|-------|
| Library crate (`--crate-type lib`/`rlib`) | worker |
| Binaries, tests, proc-macros, dylibs | local (they link or load native code) |
| Build scripts | local (they run on this machine) |
| Crates that `include!` build-script output (`OUT_DIR`) | local |
| No worker with the same `rustc -vV` | local |

A crate is compiled remotely only by a worker whose `rustc -vV` matches the
local one byte for byte. That makes the metadata it produces link with
crates built here.

**A remote failure never fails the build.** If a crate fails remotely for
any reason, compile errors included, it is compiled again locally, and the
local result is the one cargo sees.

## How a crate is sent

1. The wrapper runs the same `rustc` invocation reduced to
   `--emit=dep-info -Z binary-dep-depinfo`. This lists every source file and
   every `.rmeta`/`.rlib` the crate reads, including transitive dependencies.
   `RUSTC_BOOTSTRAP` enables the flag for this one call only.
2. Those files, minus the standard library, are sent at their absolute
   paths. In the arguments, those paths are marked with a placeholder.
3. The worker extracts them under a work directory and runs its identical
   `rustc` with `--remap-path-prefix <workdir>=`. Paths embedded in the
   output are therefore the client's own.
4. Outputs (`.rlib`, `.rmeta`, `.d`) come back into `--out-dir`, and rustc's
   diagnostics and artifact messages are replayed to cargo.

## Result cache

The coordinator keeps a content-addressed cache of rustc results
(`--result-cache-dir`, `--result-cache-max-mb`). The key covers:

- the exact `rustc -vV`;
- the arguments;
- the working and output directories;
- the environment the crate can read;
- the content of every input file. Modification times are left out, so a
  touched but unchanged file still hits.

Remote outputs are byte-for-byte reproducible: two clean builds produced
identical `.rlib`/`.rmeta` files on different workers. A cached crate
therefore keeps its dependents' keys unchanged, and a clean rebuild hits the
cache all the way up the dependency tree. Results are shared by every client
that builds the same checkout path.

| `aws-sdk-s3` release build | Time |
|----------------------------|------|
| `cargo build` (local) | 28.6 s |
| `hgbuild cargo build`, empty cache | 46.9 s |
| `hgbuild cargo build` after `cargo clean`, warm cache (112/112 crates hit) | 9.5 s |

The paths are part of the key, because they are embedded in the output.
A checkout at a different path therefore starts with its own entries.

## Limits

- **Pipelining.** cargo normally starts a dependent crate as soon as its
  dependency's metadata exists. With the wrapper it waits for the full
  remote compile, which lengthens long dependency chains.
- **Workers.** Workers need the same OS and architecture as the client,
  because proc-macro dylibs are loaded remotely, and the same toolchain.
  A toolchain pinned with `rust-toolchain.toml` must also be the worker's
  default.
- **Side inputs.** Proc-macros that read files or the environment beyond
  what rustc tracks see the worker's machine.
- **Windows.** Windows clients compile locally.

## Measured

On one machine with 12 cores and all workers on that same machine, so this
measures overhead, not speedup:

| Project | `cargo build --release` | `hgbuild cargo build --release` |
|---------|------------------------|---------------------------------|
| 8 heavy independent crates + binary | 160 s | 143 s |
| `aws-sdk-s3` (133 crates; 112 remote, 1 fell back) | 28.6 s | 40.0 s |

The speedup comes from adding machines. With crates compiling on separate
machines, the 8-crate workspace is bounded by its slowest crate (about
40 s alone) plus the link.
