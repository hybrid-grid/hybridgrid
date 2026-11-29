package output

import (
	"strings"
	"testing"
)

func TestPrintWorkersTable_ShowsToolchains(t *testing.T) {
	DisableColors()
	defer EnableColors()

	out := captureStdout(t, func() {
		PrintWorkersTable([]WorkerInfo{
			{ID: "worker-a", Arch: "amd64", Toolchains: []string{"gcc 13.2.0 x86_64-w64-mingw32", "clang 17.0.6 x86_64-pc-linux-gnu"}},
			{ID: "worker-old", Arch: "amd64"},
		}, 2, 2)
	})
	for _, want := range []string{"TOOLCHAINS", "gcc 13.2.0 x86_64-w64-mingw32", "clang 17.0.6"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
