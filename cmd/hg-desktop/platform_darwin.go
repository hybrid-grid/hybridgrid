package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func configureLogin(role appRole, program string, args []string, enabled bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "Library", "LaunchAgents")
	loginID := "com.hybridgrid.desktop." + string(role)
	path := filepath.Join(dir, loginID+".plist")
	if !enabled {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if strings.HasPrefix(program, "/Volumes/") {
		return fmt.Errorf("drag Hybrid-Grid to Applications before enabling startup at login")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	logDir := filepath.Join(home, "Library", "Logs", "HybridGrid")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	var arguments strings.Builder
	for _, argument := range append([]string{program}, args...) {
		fmt.Fprintf(&arguments, "<string>%s</string>", html.EscapeString(argument))
	}
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array>%s</array>
<key>RunAtLoad</key><true/>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>`, loginID, arguments.String(), html.EscapeString(filepath.Join(logDir, string(role)+".log")), html.EscapeString(filepath.Join(logDir, string(role)+".log")))
	return writePrivate(path, []byte(content))
}

func startTray(ctx context.Context, role appRole, program, link, api string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(program), "hg-tray"), role.name(), link, api)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func openURL(url string) error { return exec.Command("/usr/bin/open", url).Run() }

func desktopEnvironment() []string {
	env := os.Environ()
	home, _ := os.UserHomeDir()
	path := strings.Join([]string{os.Getenv("PATH"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin",
		filepath.Join(home, ".cargo/bin"), filepath.Join(home, ".local/bin"), filepath.Join(home, "flutter/bin")}, ":")
	return append(env, "PATH="+strings.Trim(path, ":"))
}
