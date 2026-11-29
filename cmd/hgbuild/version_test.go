package main

import (
	"runtime/debug"
	"testing"
)

func TestFormatVersion(t *testing.T) {
	tests := []struct {
		name     string
		settings []debug.BuildSetting
		want     string
	}{
		{"no vcs info", nil, "v1.2.3"},
		{"commit", []debug.BuildSetting{{Key: "vcs.revision", Value: "154fbc3aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}, "v1.2.3 (commit 154fbc3aaaaa)"},
		{"modified tree", []debug.BuildSetting{
			{Key: "vcs.revision", Value: "154fbc3"},
			{Key: "vcs.modified", Value: "true"},
		}, "v1.2.3 (commit 154fbc3, modified)"},
		{"clean tree", []debug.BuildSetting{
			{Key: "vcs.revision", Value: "154fbc3"},
			{Key: "vcs.modified", Value: "false"},
		}, "v1.2.3 (commit 154fbc3)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatVersion("v1.2.3", tt.settings); got != tt.want {
				t.Errorf("formatVersion = %q, want %q", got, tt.want)
			}
		})
	}
}
