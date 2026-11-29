// Package rustwrap is hgbuild's RUSTC_WRAPPER mode: cargo runs
// `hgbuild <rustc> <args>` for every crate, and library crates are
// compiled on a worker with the exact same rustc, everything else (and
// anything the cluster cannot do) by the local rustc.
package rustwrap

import (
	"path/filepath"
	"strings"
)

// valueFlags are rustc flags that take a value, as a separate argument
// or joined with "=" (long flags) or directly (short flags: -Lfoo).
var valueFlags = map[string]bool{
	"--crate-name": true, "--crate-type": true, "--edition": true, "--emit": true,
	"--out-dir": true, "-o": true, "-L": true, "--extern": true, "-C": true,
	"--codegen": true, "--cfg": true, "--check-cfg": true, "--target": true,
	"--cap-lints": true, "--error-format": true, "--json": true, "--color": true,
	"--print": true, "-A": true, "-W": true, "-D": true, "-F": true,
	"--allow": true, "--warn": true, "--deny": true, "--forbid": true,
	"--force-warn": true, "--explain": true, "--sysroot": true, "-Z": true,
	"--remap-path-prefix": true, "--diagnostic-width": true, "--env-set": true,
}

// arg is one flag (with its value) or positional argument.
type arg struct {
	flag  string // "" for a positional argument
	value string
}

// splitArgs groups rustc arguments into flags and positionals,
// normalizing "--flag value", "--flag=value" and "-Lvalue".
func splitArgs(args []string) []arg {
	var out []arg
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case !strings.HasPrefix(a, "-") || a == "-":
			out = append(out, arg{value: a})
		case strings.HasPrefix(a, "--"):
			if eq := strings.IndexByte(a, '='); eq > 0 && valueFlags[a[:eq]] {
				out = append(out, arg{flag: a[:eq], value: a[eq+1:]})
			} else if valueFlags[a] && i+1 < len(args) {
				out = append(out, arg{flag: a, value: args[i+1]})
				i++
			} else {
				out = append(out, arg{flag: a})
			}
		default: // short flag
			short := a[:2]
			switch {
			case !valueFlags[short]:
				out = append(out, arg{flag: a})
			case len(a) > 2:
				out = append(out, arg{flag: short, value: a[2:]})
			case i+1 < len(args):
				out = append(out, arg{flag: short, value: args[i+1]})
				i++
			default:
				out = append(out, arg{flag: a})
			}
		}
	}
	return out
}

// joinArgs turns grouped arguments back into rustc arguments.
func joinArgs(in []arg) []string {
	out := make([]string, 0, len(in)*2)
	for _, a := range in {
		switch {
		case a.flag == "":
			out = append(out, a.value)
		case a.value == "" && !valueFlags[a.flag]:
			out = append(out, a.flag)
		default:
			out = append(out, a.flag, a.value)
		}
	}
	return out
}

// invocation is what the wrapper needs to know about one rustc call.
type invocation struct {
	args       []arg
	crateName  string
	crateTypes []string
	outDir     string // absolute
	input      string // absolute
	externs    []string
}

// parse reads a rustc invocation and reports whether it can run
// remotely: a library crate compiled to --out-dir from a source file.
// Binaries, tests, proc-macros and dylibs link or load native code, and
// build scripts run on this machine, so they stay local; so do queries
// (-vV, --print) and anything this wrapper does not understand.
func parse(args []string, cwd string) (*invocation, bool) {
	inv := &invocation{args: splitArgs(args)}
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(cwd, p)
	}
	for _, a := range inv.args {
		switch a.flag {
		case "":
			if a.value == "-" || inv.input != "" {
				return nil, false
			}
			inv.input = abs(a.value)
		case "--crate-name":
			inv.crateName = a.value
		case "--crate-type":
			inv.crateTypes = append(inv.crateTypes, strings.Split(a.value, ",")...)
		case "--out-dir":
			inv.outDir = abs(a.value)
		case "--extern":
			if eq := strings.IndexByte(a.value, '='); eq > 0 {
				inv.externs = append(inv.externs, abs(a.value[eq+1:]))
			}
		case "--emit":
			if strings.Contains(a.value, "=") { // explicit output paths
				return nil, false
			}
		case "-o", "--print", "--test", "-V", "--version", "-vV", "--explain":
			return nil, false
		default:
			if strings.HasPrefix(a.flag, "@") {
				return nil, false
			}
		}
	}
	if inv.input == "" || inv.outDir == "" || strings.HasPrefix(inv.crateName, "build_script_") {
		return nil, false
	}
	if len(inv.crateTypes) == 0 {
		return nil, false // rustc defaults to bin
	}
	for _, t := range inv.crateTypes {
		if t != "lib" && t != "rlib" {
			return nil, false
		}
	}
	return inv, true
}

// remoteArgs rewrites path-bearing arguments to absolute paths behind
// the root placeholder and drops incremental compilation (its cache
// lives on this machine).
func (inv *invocation) remoteArgs(cwd, placeholder string) []string {
	abs := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		return placeholder + filepath.Clean(p)
	}
	out := make([]arg, 0, len(inv.args))
	for _, a := range inv.args {
		switch a.flag {
		case "":
			a.value = abs(a.value)
		case "--out-dir":
			a.value = abs(a.value)
		case "-L":
			if eq := strings.IndexByte(a.value, '='); eq > 0 {
				a.value = a.value[:eq+1] + abs(a.value[eq+1:])
			} else {
				a.value = abs(a.value)
			}
		case "--extern":
			if eq := strings.IndexByte(a.value, '='); eq > 0 {
				a.value = a.value[:eq+1] + abs(a.value[eq+1:])
			}
		case "-C", "--codegen":
			if strings.HasPrefix(a.value, "incremental=") {
				continue
			}
		}
		out = append(out, a)
	}
	return joinArgs(out)
}

// depInfoArgs is the invocation reduced to writing dep-info into dir,
// with every crate file it reads listed (-Z binary-dep-depinfo).
func (inv *invocation) depInfoArgs(dir string) []string {
	out := make([]arg, 0, len(inv.args)+3)
	for _, a := range inv.args {
		switch a.flag {
		case "--emit", "--out-dir", "--error-format", "--json", "--color":
			continue
		case "-C", "--codegen":
			if strings.HasPrefix(a.value, "incremental=") {
				continue
			}
		}
		out = append(out, a)
	}
	out = append(out,
		arg{flag: "--emit", value: "dep-info"},
		arg{flag: "--out-dir", value: dir},
		arg{flag: "-Z", value: "binary-dep-depinfo"},
	)
	return joinArgs(out)
}
