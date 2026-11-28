// Package rustdist holds what the hgbuild rustc wrapper and the worker
// agree on for distributed rustc invocations.
package rustdist

// RootPlaceholder prefixes every absolute path in a distributed rustc
// invocation's arguments. The worker extracts the inputs (stored at
// their absolute client paths) into a work directory and replaces the
// placeholder with it, then strips that directory again from what it
// sends back (dep-info files, diagnostics) so the client sees its own
// paths.
const RootPlaceholder = "{{HG_ROOT}}"
