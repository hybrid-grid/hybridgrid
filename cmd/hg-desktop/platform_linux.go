//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func configureLogin(role appRole, program string, args []string, enabled bool) error {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	entry := filepath.Join(configDir, "autostart", "com.hybridgrid.desktop."+string(role)+".desktop")
	if !enabled {
		if err := os.Remove(entry); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to remove desktop autostart entry: %w", err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		return fmt.Errorf("failed to create desktop autostart directory: %w", err)
	}
	command := make([]string, 0, len(args)+1)
	command = append(command, desktopEntryArg(program))
	for _, arg := range args {
		command = append(command, desktopEntryArg(arg))
	}
	content := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=%s\nExec=%s\nTerminal=false\nX-GNOME-Autostart-enabled=true\n",
		role.name(), strings.Join(command, " "))
	if err := os.WriteFile(entry, []byte(content), 0o600); err != nil {
		return fmt.Errorf("failed to write desktop autostart entry: %w", err)
	}
	return nil
}

func desktopEntryArg(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	value = strings.ReplaceAll(value, "`", "\\`")
	value = strings.ReplaceAll(value, "$", "\\$")
	value = strings.ReplaceAll(value, "%", "%%")
	return `"` + value + `"`
}

func startTray(context.Context, appRole, string, string, string) (*exec.Cmd, error) { return nil, nil }
func openURL(url string) error                                                      { return exec.Command("xdg-open", url).Start() }
func desktopEnvironment() []string                                                  { return os.Environ() }
