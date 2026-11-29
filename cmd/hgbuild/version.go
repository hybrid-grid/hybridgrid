package main

import (
	"runtime/debug"
	"strings"
)

// versionString is the version plus, when the binary was built from a git
// checkout, the commit it came from. A plain `go build` leaves the version at
// its v0.0.0-dev default, which says nothing about which source the binary is:
// the commit is what tells a field report apart from the current main.
func versionString() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version
	}
	return formatVersion(version, info.Settings)
}

func formatVersion(v string, settings []debug.BuildSetting) string {
	var rev, modified string
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev == "" {
		return v
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	var b strings.Builder
	b.WriteString(v)
	b.WriteString(" (commit ")
	b.WriteString(rev)
	if modified == "true" {
		b.WriteString(", modified")
	}
	b.WriteString(")")
	return b.String()
}
