# TypeScript Builds

`hgbuild tsc -b` builds a TypeScript **project-references** graph (what
`tsc -b` builds) on the cluster. Each referenced project becomes one
`tsc -p` task. A task is sent as soon as the projects it references are
built, so independent projects compile in parallel on different workers.

A single project cannot be split: `tsc` type-checks a whole program in one
process. The cluster helps when a repository has several projects, as most
monorepos do. Local `tsc -b` builds them one after another on one core.

## Usage

```bash
hgbuild tsc -b                 # tsconfig.json in the current directory
hgbuild tsc -b packages/app    # one project and everything it references
```

Outputs (`.js`, `.d.ts`, maps, `.tsbuildinfo`) are written back where
`tsc -b` would write them. Because `.tsbuildinfo` comes back too,
incremental builds work: an unchanged project emits nothing.

When no coordinator is reachable, `hgbuild tsc` runs `tsc -b` locally
(disable with `--no-fallback`).

## What each task carries

- **Source.** The archive contains the workspace root, which is the
  nearest directory with a lockfile, `.git` or `node_modules`. It leaves out
  `.git`, `node_modules`, and the directories of projects the task does not
  reference. Outputs of referenced projects that were built earlier in the
  run are included, so `tsc -p` finds their declarations.
- **`node_modules`.** All `node_modules` trees, including workspace symlinks,
  form one dependency layer, keyed by a hash of file metadata. The client
  names the layer by hash, so it uploads the layer only when the coordinator
  reports it missing. The coordinator keeps the layer (`--deps-cache-dir`)
  and forwards it to each worker once. Workers keep it in
  `--deps-cache-dir` and resend it if they evicted it.
- **Compiler.** Workers run the project's own
  `node_modules/typescript/bin/tsc` when present, so every machine uses the
  pinned version. Otherwise they use `tsc` on `PATH`.

Workers need Node.js (they advertise it automatically).

## Result cache

The coordinator caches each project's outputs by content: the project, the
dependency layer, and the content of every source file. Modification times
are left out. Rebuilding identical sources, for example after deleting
`dist/` or on another machine with the same `node_modules`, returns the
outputs without running `tsc` (shown as `(cache)`). Only projects with a
dependency layer are cached, because the layer pins the TypeScript version;
without one, workers would each use their own `tsc`.

## Measured

Eight independent packages, each about 8.7 s of `tsc` on one machine with
12 cores:

| Build | Time |
|-------|------|
| `tsc -b` (local) | 80.3 s |
| `hgbuild tsc -b` (10 workers on the same machine) | 21.1 s |
