package capability

import (
	"context"
	"errors"
	"testing"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/toolchain"
)

func TestAttachCompilerIdentities(t *testing.T) {
	known := map[string]toolchain.Identity{
		"gcc":                    {Family: toolchain.FamilyGCC, Version: "13.2.0", Target: "x86_64-w64-mingw32"},
		"g++":                    {Family: toolchain.FamilyGCC, Version: "13.2.0", Target: "x86_64-w64-mingw32"},
		"clang":                  {Family: toolchain.FamilyClang, Version: "17.0.6", Target: "x86_64-pc-linux-gnu"},
		"x86_64-w64-mingw32-gcc": {Family: toolchain.FamilyGCC, Version: "12.2.0", Target: "x86_64-w64-mingw32"},
	}
	probe := func(_ context.Context, compiler string) (toolchain.Identity, error) {
		if id, ok := known[compiler]; ok {
			return id, nil
		}
		return toolchain.Identity{}, errors.New("cannot run")
	}

	tests := []struct {
		name      string
		compilers []string
		want      map[string]string // name -> "family version target"
	}{
		{
			name:      "reports every probeable compiler",
			compilers: []string{"gcc", "g++", "clang", "x86_64-w64-mingw32-gcc"},
			want: map[string]string{
				"gcc":                    "gcc 13.2.0 x86_64-w64-mingw32",
				"g++":                    "gcc 13.2.0 x86_64-w64-mingw32",
				"clang":                  "clang 17.0.6 x86_64-pc-linux-gnu",
				"x86_64-w64-mingw32-gcc": "gcc 12.2.0 x86_64-w64-mingw32",
			},
		},
		{
			name:      "skips cl.exe and compilers that fail to probe",
			compilers: []string{"gcc", "clang++", "cl.exe"},
			want:      map[string]string{"gcc": "gcc 13.2.0 x86_64-w64-mingw32"},
		},
		{
			name:      "no compilers",
			compilers: nil,
			want:      map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cap := &pb.CppCapability{Compilers: tt.compilers}
			attachCompilerIdentities(context.Background(), cap, probe)

			got := map[string]string{}
			for _, id := range cap.CompilerIdentities {
				got[id.Name] = toolchain.FromProto(id).String()
			}
			if len(got) != len(tt.want) {
				t.Fatalf("identities = %v, want %v", got, tt.want)
			}
			for name, want := range tt.want {
				if got[name] != want {
					t.Errorf("%s = %q, want %q", name, got[name], want)
				}
			}
		})
	}
}
