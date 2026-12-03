package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

type ports struct {
	coordinator int
	ops         int
	dashboard   int
	worker      int
	metrics     int
}

func desktopPorts(offset int, cfg settings) ports {
	coordinator, ops, dashboard := cfg.CoordinatorPort, cfg.OpsPort, cfg.DashboardPort
	if coordinator == 0 {
		coordinator = 9000
	}
	if ops == 0 {
		ops = 8080
	}
	if dashboard == 0 {
		dashboard = 2604
	}
	return ports{coordinator + offset, ops + offset, dashboard + offset, 50052 + offset, 9090 + offset}
}

func (p ports) coordinatorAddress() string { return fmt.Sprintf("127.0.0.1:%d", p.coordinator) }
func (p ports) webConsole() string         { return fmt.Sprintf("http://127.0.0.1:%d", p.dashboard) }

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
}

type desktop struct {
	mu       sync.Mutex
	role     appRole
	dir      string
	binaries string
	program  string
	ports    ports
	offset   int
	startup  []string
	cfg      settings
	children []*child
	message  string
	retryAt  time.Time
	quitting bool
	cancel   context.CancelFunc
}

func binName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func (app *desktop) spawn(name string, args ...string) error {
	file, err := os.OpenFile(filepath.Join(app.dir, name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	cmd := exec.Command(filepath.Join(app.binaries, binName(name)), args...)
	cmd.Dir = app.dir
	cmd.Env = desktopEnvironment()
	cmd.Stdout, cmd.Stderr = file, file
	hideConsole(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start %s: %w", name, err)
	}
	proc := &child{cmd: cmd, done: make(chan struct{})}
	app.children = append(app.children, proc)
	go func() {
		_ = cmd.Wait()
		close(proc.done)
	}()
	return nil
}

func (app *desktop) startLocked() error {
	if err := app.cfg.validate(app.role); err != nil {
		return err
	}
	location := func(name string) string { return filepath.Join(app.dir, name) }
	if app.role == workerRole {
		return app.spawn("hg-worker", "serve", "--coordinator", app.cfg.Coordinator, "--worker-id", app.cfg.WorkerID,
			"--port", strconv.Itoa(app.ports.worker), "--http-port", strconv.Itoa(app.ports.metrics),
			"--token", app.cfg.Token, "--require-lease", "--max-parallel", "1",
			"--deps-cache-dir", location("worker-deps"), "--project-store-dir", location("projects"))
	}
	err := app.spawn("hg-coord", "serve", "--grpc-port", strconv.Itoa(app.ports.coordinator), "--http-port", strconv.Itoa(app.ports.ops), "--token", app.cfg.ClusterToken, "--data-dir", location("coord"),
		"--artifact-dir", location("artifacts"), "--gradle-cache-dir", location("gradle"),
		"--deps-cache-dir", location("coord-deps"), "--result-cache-dir", location("results"))
	if err != nil {
		return err
	}
	return app.spawn("hg-dashboard", "serve", "--insecure", "--listen-host", "127.0.0.1", "--port", strconv.Itoa(app.ports.dashboard),
		"--coordinator", app.ports.coordinatorAddress(), "--coordinator-token", app.cfg.ClusterToken)
}

func (app *desktop) stopLocked() {
	for i := len(app.children) - 1; i >= 0; i-- {
		proc := app.children[i]
		select {
		case <-proc.done:
			continue
		default:
		}
		stopChild(proc)
	}
	app.children = nil
}

func (app *desktop) reconcile() {
	if !app.cfg.Enabled || app.quitting {
		return
	}
	for _, proc := range app.children {
		select {
		case <-proc.done:
			app.stopLocked()
			app.retryAt = time.Now().Add(10 * time.Second)
			app.message = "A background process stopped. Retrying in 10 seconds. See the service logs for details."
		default:
		}
		if len(app.children) == 0 {
			break
		}
	}
	if len(app.children) == 0 && !time.Now().Before(app.retryAt) {
		if err := app.startLocked(); err != nil {
			app.stopLocked()
			app.retryAt = time.Now().Add(10 * time.Second)
			app.message = err.Error()
			return
		}
		app.message = ""
	}
}

func (app *desktop) supervisor(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		app.mu.Lock()
		app.reconcile()
		app.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// apply persists the desired state and configures login startup before
// releasing work or starting a new worker.
func (app *desktop) apply(cfg settings) error {
	if app.quitting {
		return fmt.Errorf("the application is closing")
	}
	if !cfg.Enabled {
		app.stopLocked()
		app.cfg = cfg
		app.message = ""
		return errors.Join(saveSettings(app.dir, cfg), configureLogin(app.role, app.program, app.startup, false))
	}
	if err := cfg.validate(app.role); err != nil {
		return err
	}
	if err := saveSettings(app.dir, cfg); err != nil {
		return err
	}
	if err := configureLogin(app.role, app.program, app.startup, true); err != nil {
		return errors.Join(err, saveSettings(app.dir, app.cfg))
	}
	if cfg != app.cfg {
		app.stopLocked()
	}
	app.cfg = cfg
	app.ports = desktopPorts(app.offset, cfg)
	app.retryAt = time.Time{}
	app.message = ""
	app.reconcile()
	return nil
}
