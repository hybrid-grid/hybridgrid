package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func configureLogin(role appRole, program string, args []string, enabled bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if enabled {
		command := append([]string{program}, args...)
		for i, argument := range command {
			command[i] = syscall.EscapeArg(argument)
		}
		return key.SetStringValue("HybridGrid"+role.label(), strings.Join(command, " "))
	}
	err = key.DeleteValue("HybridGrid" + role.label())
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func tryLock(file *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}

func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func stopChild(proc *child) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "taskkill.exe", "/T", "/F", "/PID", strconv.Itoa(proc.cmd.Process.Pid))
	hideConsole(cmd)
	_ = cmd.Run()
	_ = proc.cmd.Process.Kill()
	<-proc.done
}

func openURL(url string) error {
	value, err := windows.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, value, nil, nil, windows.SW_SHOWNORMAL)
}

func desktopEnvironment() []string { return os.Environ() }

func startTray(ctx context.Context, role appRole, _ string, link, api string) (*exec.Cmd, error) {
	script := strings.NewReplacer("CONTROL_URL", link, "TRAY_URL", api, "APP_NAME", role.name()).Replace(trayScript)
	code := utf16.Encode([]rune(script))
	bytes := make([]byte, len(code)*2)
	for i, value := range code {
		binary.LittleEndian.PutUint16(bytes[i*2:], value)
	}
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-EncodedCommand", base64.StdEncoding.EncodeToString(bytes))
	hideConsole(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

const trayScript = `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$icon = New-Object Windows.Forms.NotifyIcon
$icon.Icon = [Drawing.SystemIcons]::Application
$icon.Text = "APP_NAME"
$icon.Visible = $true
$menu = New-Object Windows.Forms.ContextMenuStrip
$state = $menu.Items.Add("APP_NAME")
$state.Enabled = $false
$null = $menu.Items.Add("Open control center", $null, { Start-Process "CONTROL_URL" })
$null = $menu.Items.Add("Quit APP_NAME", $null, {
  try { Invoke-RestMethod -Uri "TRAY_URL" -Method Post -TimeoutSec 2 | Out-Null } catch {}
  [Windows.Forms.Application]::Exit()
})
$icon.ContextMenuStrip = $menu
$icon.add_DoubleClick({ Start-Process "CONTROL_URL" })
$timer = New-Object Windows.Forms.Timer
$timer.Interval = 3000
$timer.add_Tick({
  try {
    $status = Invoke-RestMethod -Uri "TRAY_URL" -TimeoutSec 2
    $state.Text = $status.state
    $icon.Text = "APP_NAME"
  } catch { $state.Text = "Unavailable" }
})
$timer.Start()
try { [Windows.Forms.Application]::Run() } finally { $timer.Dispose(); $icon.Dispose() }
`
