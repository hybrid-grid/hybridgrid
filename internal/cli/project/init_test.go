package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectAndTemplate(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  []string // detected target names
	}{
		{"empty", nil, nil},
		{"cmake wins over make", map[string]string{"CMakeLists.txt": "", "Makefile": ""}, []string{"app"}},
		{"make", map[string]string{"Makefile": ""}, []string{"app"}},
		{"cargo + ts", map[string]string{"Cargo.toml": "", "tsconfig.json": "{}"}, []string{"rust", "ts"}},
		{"flutter", map[string]string{"pubspec.yaml": "name: app\ndependencies:\n  flutter:\n    sdk: flutter\n"}, []string{"android"}},
		{"plain dart is not flutter", map[string]string{"pubspec.yaml": "name: cli\n"}, nil},
		{"unity", map[string]string{"ProjectSettings/ProjectVersion.txt": "m_EditorVersion: 2023.2.5f1\n", "Assets/x": ""}, []string{"game"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for p, data := range tt.files {
				full := filepath.Join(dir, p)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			found := Detect(dir)
			var names []string
			for _, d := range found {
				names = append(names, d.Name)
			}
			if strings.Join(names, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("detected %v, want %v", names, tt.want)
			}

			// What init writes must load as is, with no variables set.
			tmpl := Template(found)
			cfg, err := Parse([]byte(tmpl), lookup(nil))
			if err != nil {
				t.Fatalf("generated config does not parse: %v\n%s", err, tmpl)
			}
			if len(found) > 0 && cfg.Default != found[0].Name {
				t.Fatalf("default = %q", cfg.Default)
			}
			if tt.name == "unity" && cfg.Targets["game"].Unity.Version != "2023.2.5f1" {
				t.Fatalf("unity version = %q", cfg.Targets["game"].Unity.Version)
			}
		})
	}
}
