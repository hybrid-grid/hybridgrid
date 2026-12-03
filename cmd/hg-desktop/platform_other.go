//go:build !darwin && !windows && !linux

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

func configureLogin(_ appRole, _ string, _ []string, enabled bool) error {
	if enabled {
		return fmt.Errorf("desktop login startup is supported on Windows and macOS")
	}
	return nil
}
func startTray(context.Context, appRole, string, string, string) (*exec.Cmd, error) { return nil, nil }
func openURL(url string) error                                                      { return exec.Command("xdg-open", url).Start() }
func desktopEnvironment() []string                                                  { return os.Environ() }
