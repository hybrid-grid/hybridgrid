// Package toolchain identifies the C/C++ compiler a translation unit was
// preprocessed with, and decides whether another compiler can compile that
// preprocessed output.
//
// Preprocessed source has the preprocessing compiler's headers baked in: GCC
// 16's <stddef.h> assumes the C23 default (nullptr is a keyword), so feeding
// that output to an older GCC fails with errors that look like ordinary
// compile errors. The client therefore reports its compiler's identity with
// each request, workers report theirs at registration, and the coordinator
// only pairs compilers of the same family, target triple and major version.
package toolchain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// Compiler families. Apple's clang is its own family: it numbers releases
// independently of LLVM and ships different headers and libc++.
const (
	FamilyGCC        = "gcc"
	FamilyClang      = "clang"
	FamilyAppleClang = "apple-clang"
)

// Identity describes one compiler installation.
type Identity struct {
	// Name is the command name the compiler is invoked by ("gcc"); only set
	// for worker-advertised compilers.
	Name string
	// Family is one of the Family* constants.
	Family string
	// Version is the full version, e.g. "16.2.0".
	Version string
	// Target is the target triple as the compiler reports it (-dumpmachine).
	Target string
}

// String renders the identity for logs and error messages.
func (i Identity) String() string {
	parts := make([]string, 0, 3)
	for _, p := range []string{i.Family, i.Version, i.Target} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "unknown compiler"
	}
	return strings.Join(parts, " ")
}

// Major returns the major version number, or -1 when the version is unknown.
func (i Identity) Major() int {
	return majorOf(i.Version)
}

func majorOf(version string) int {
	end := strings.IndexFunc(version, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(version)
	}
	if end == 0 {
		return -1
	}
	n, err := strconv.Atoi(version[:end])
	if err != nil {
		return -1
	}
	return n
}

// ToProto converts to the wire form; a zero Identity yields nil.
func (i Identity) ToProto() *pb.CompilerIdentity {
	if i == (Identity{}) {
		return nil
	}
	return &pb.CompilerIdentity{Name: i.Name, Family: i.Family, Version: i.Version, Target: i.Target}
}

// FromProto converts from the wire form; nil yields the zero Identity.
func FromProto(p *pb.CompilerIdentity) Identity {
	if p == nil {
		return Identity{}
	}
	return Identity{Name: p.Name, Family: p.Family, Version: p.Version, Target: p.Target}
}

// Known reports whether the identity says anything at all.
func (i Identity) Known() bool {
	return i.Family != "" || i.Version != "" || i.Target != ""
}

var (
	clangVersionRe = regexp.MustCompile(`(?i)(?:clang|llvm) version (\d+(?:\.\d+){0,2})`)
	// GNU --version first lines end in the version, optionally followed by a
	// build date and vendor tail: "gcc (GCC) 14.1.1 20240522 (Red Hat ...)".
	gnuVersionRe = regexp.MustCompile(`\)\s+(\d+\.\d+(?:\.\d+)?)(?:\s|$)`)
	plainVerRe   = regexp.MustCompile(`^\d+(?:\.\d+){0,2}$`)
	gnuStyleRe   = regexp.MustCompile(`^\S+ \([^)]*\) \d+\.\d+`)
)

// ParseIdentity builds an Identity from the outputs of `<cc> --version`,
// `<cc> -dumpfullversion -dumpversion` and `<cc> -dumpmachine`. Any of them
// may be empty. ok is false when the family or version cannot be determined
// (an unknown compiler is never filtered on).
func ParseIdentity(versionText, fullVersion, machine string) (Identity, bool) {
	id := Identity{Target: strings.TrimSpace(firstLine(machine))}
	lower := strings.ToLower(versionText)
	first := firstLine(versionText)

	switch {
	case strings.Contains(lower, "apple clang") || strings.Contains(lower, "apple llvm"):
		id.Family = FamilyAppleClang
	case strings.Contains(lower, "clang"):
		id.Family = FamilyClang
	case strings.Contains(lower, "gcc") || strings.Contains(lower, "g++") ||
		strings.Contains(lower, "free software foundation") || gnuStyleRe.MatchString(first):
		id.Family = FamilyGCC
	default:
		return Identity{}, false
	}

	switch id.Family {
	case FamilyGCC:
		if v := strings.TrimSpace(firstLine(fullVersion)); plainVerRe.MatchString(v) {
			id.Version = v
		} else if m := gnuVersionRe.FindStringSubmatch(first); m != nil {
			id.Version = m[1]
		}
	default:
		// clang's -dumpversion reports a fake GCC compatibility version
		// (4.2.1), so only --version is authoritative.
		if m := clangVersionRe.FindStringSubmatch(versionText); m != nil {
			id.Version = m[1]
		}
	}
	if id.Version == "" {
		return Identity{}, false
	}
	return id, true
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return s
}

// NormalizeName reduces a compiler command (possibly a path, possibly with an
// .exe suffix) to the bare name workers advertise: "C:\mingw64\bin\gcc.exe"
// and "/usr/bin/gcc" both give "gcc".
func NormalizeName(compiler string) string {
	if i := strings.LastIndexAny(compiler, `/\`); i >= 0 {
		compiler = compiler[i+1:]
	}
	compiler = strings.ToLower(compiler)
	return strings.TrimSuffix(compiler, ".exe")
}

// knownVendors are the second component of a target triple that carries no
// ABI information, so "x86_64-pc-linux-gnu" and "x86_64-linux-gnu" (the same
// toolchain built by different distributions) compare equal.
var knownVendors = map[string]struct{}{
	"pc": {}, "unknown": {}, "w64": {}, "redhat": {}, "apple": {}, "suse": {},
	"none": {}, "alpine": {},
}

// NormalizeTarget canonicalises a target triple for comparison: lowercases,
// maps arch aliases (amd64 -> x86_64, arm64 -> aarch64), drops the vendor
// component, strips the OS version suffix (darwin23.4.0 -> darwin) and
// treats a bare "linux" as "linux-gnu".
func NormalizeTarget(target string) string {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		return ""
	}
	parts := strings.Split(target, "-")
	switch parts[0] {
	case "amd64":
		parts[0] = "x86_64"
	case "arm64":
		parts[0] = "aarch64"
	}
	if len(parts) >= 3 {
		if _, ok := knownVendors[parts[1]]; ok {
			parts = append(parts[:1], parts[2:]...)
		}
	}
	for i, p := range parts {
		if strings.HasPrefix(p, "darwin") {
			parts[i] = "darwin"
		}
	}
	if len(parts) == 2 && parts[1] == "linux" {
		parts = append(parts, "gnu")
	}
	return strings.Join(parts, "-")
}

// Compatible reports whether source preprocessed with client can be compiled
// by worker. A dimension unknown on either side is not compared, so partial
// information never excludes a worker; reason names the first mismatch.
func Compatible(client, worker Identity) (ok bool, reason string) {
	if client.Family != "" && worker.Family != "" && client.Family != worker.Family {
		return false, fmt.Sprintf("compiler family %s != %s", client.Family, worker.Family)
	}
	if ct, wt := NormalizeTarget(client.Target), NormalizeTarget(worker.Target); ct != "" && wt != "" && ct != wt {
		return false, fmt.Sprintf("target %s != %s", client.Target, worker.Target)
	}
	if cm, wm := client.Major(), worker.Major(); cm >= 0 && wm >= 0 && cm != wm {
		return false, fmt.Sprintf("major version %d != %d", cm, wm)
	}
	return true, ""
}
