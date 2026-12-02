package project

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Detected is one target hgbuild init found in a project.
type Detected struct {
	Name string
	// YAML is the target's body, indented under targets.<Name>.
	YAML string
	// Why says what gave it away, for the generated comment.
	Why string
}

// Detect inspects dir and proposes targets for the build systems it finds.
func Detect(dir string) []Detected {
	has := func(name string) bool { return exists(filepath.Join(dir, name)) }
	jobs := fmt.Sprintf("-j%d", 2*runtime.NumCPU())
	var found []Detected

	switch {
	case has("CMakeLists.txt"):
		found = append(found, Detected{Name: "app", Why: "CMakeLists.txt", YAML: `type: cmake
build_dir: build
configure_args: ["-G", "Ninja", "-DCMAKE_BUILD_TYPE=Release"]
output: dist
artifacts: ["build/app"]        # files to collect into output; adjust`})
	case has("Makefile") || has("makefile") || has("GNUmakefile"):
		found = append(found, Detected{Name: "app", Why: "Makefile", YAML: fmt.Sprintf(`type: make
args: ["%s"]
output: dist
artifacts: ["app"]              # files to collect into output; adjust`, jobs)})
	case has("build.ninja"):
		found = append(found, Detected{Name: "app", Why: "build.ninja", YAML: `type: ninja
output: dist
artifacts: ["app"]              # files to collect into output; adjust`})
	}
	if has("Cargo.toml") {
		found = append(found, Detected{Name: "rust", Why: "Cargo.toml", YAML: `type: cargo
args: ["build", "--release"]
output: dist
artifacts: ["target/release/*"]   # narrow to your binaries`})
	}
	if has("tsconfig.json") {
		found = append(found, Detected{Name: "ts", Why: "tsconfig.json", YAML: `type: tsc
project: .                      # tsconfig with project references`})
	}
	if pubspecIsFlutter(filepath.Join(dir, "pubspec.yaml")) {
		found = append(found, Detected{Name: "android", Why: "pubspec.yaml (Flutter)", YAML: `type: flutter
flutter:
  target: apk                   # apk | appbundle
  mode: release
output: dist/android`})
	}
	if v := unityVersion(dir); v != "" || has("ProjectSettings") && has("Assets") {
		version := v
		if version == "" {
			version = "2022.3.0f1"
		}
		found = append(found, Detected{Name: "game", Why: "ProjectSettings/ (Unity)", YAML: fmt.Sprintf(`type: unity
unity:
  platform: linux               # linux | windows | macos | android | ios | webgl
  build_method: BuildScript.Build
  version: "%s"
output: dist/game`, version)})
	}
	return found
}

// Template returns a commented hgbuild.yaml for the detected targets.
func Template(found []Detected) string {
	var b strings.Builder
	b.WriteString(`# hgbuild.yaml — Hybrid-Grid project configuration.
# Build with:  hgbuild run [target]      List:  hgbuild run --list
# Command-line flags and HG_* environment variables override these values.
version: 1

client:
  coordinator: ${HG_COORDINATOR:-auto}  # host:port, or auto for mDNS discovery
  token: ${HG_TOKEN:-}                  # cluster token, if the coordinator has one
  # timeout: 2m                         # one coordinator request or remote compile
  # compile_timeout: 10m                # one remote compile (large units, qemu)
  # build_timeout: 45m                  # one Flutter or Unity build on a worker
  # rustc_timeout: 15m                  # one Rust crate on a worker (hgbuild cargo)
  # direct: true                        # sources straight to workers
  # fallback: true                      # compile locally if the cluster is down
  # verbose: false
  # tls: { cert: certs/client.pem, key: certs/client-key.pem, ca: certs/ca.pem }

# cache:
#   enabled: true
#   dir: .hgcache                       # default: the user cache directory
#   max_size_mb: 10240
#   ttl_hours: 168

`)
	if len(found) == 0 {
		b.WriteString(`default: app
targets:
  app:
    type: make                          # make | ninja | cmake | wrap | cargo | tsc | flutter | unity | plugin
    args: ["-j16"]
    output: dist                        # where finished outputs are gathered
    artifacts: ["app"]                  # files (globs) copied into output
    # publish: true                     # also upload them for the dashboard
`)
		return b.String()
	}
	fmt.Fprintf(&b, "default: %s\ntargets:\n", found[0].Name)
	for _, d := range found {
		fmt.Fprintf(&b, "  %s:                     # detected from %s\n", d.Name, d.Why)
		for _, line := range strings.Split(d.YAML, "\n") {
			fmt.Fprintf(&b, "    %s\n", line)
		}
	}
	return b.String()
}

func pubspecIsFlutter(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && regexp.MustCompile(`(?m)^\s*flutter\s*:`).Match(data)
}

// unityVersion reads the editor version from ProjectSettings/ProjectVersion.txt.
func unityVersion(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "ProjectSettings", "ProjectVersion.txt"))
	if err != nil {
		return ""
	}
	m := regexp.MustCompile(`m_EditorVersion:\s*(\S+)`).FindSubmatch(data)
	if m == nil {
		return ""
	}
	return string(m[1])
}
