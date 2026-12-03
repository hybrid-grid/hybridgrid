package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/observability/ui"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	background := flag.Bool("background", false, "start at login without opening a browser")
	dataDir := flag.String("data-dir", "", "override the desktop application's settings directory")
	portOffset := flag.Int("port-offset", 0, "shift service ports for an isolated local instance")
	flag.Parse()
	role := appRole(buildRole)
	if role != workerRole && role != coordinatorRole {
		return fmt.Errorf("unsupported desktop build role %q", buildRole)
	}
	if *portOffset < 0 || *portOffset > 15000 {
		return fmt.Errorf("port offset must be between 0 and 15000")
	}

	root, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "HybridGrid", "Desktop", role.label())
	if *dataDir != "" {
		dir = *dataDir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	return launch(role, dir, program, *background, *portOffset)
}

func launch(role appRole, dir, program string, background bool, offset int) error {
	lock, err := os.OpenFile(filepath.Join(dir, "desktop.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	locked, err := tryLock(lock)
	if err != nil {
		return err
	}
	sessionPath := filepath.Join(dir, "desktop.url")
	if !locked {
		if background {
			return nil
		}
		for i := 0; i < 20; i++ {
			if url, _ := os.ReadFile(sessionPath); strings.HasPrefix(string(url), "http://127.0.0.1:") {
				return openURL(string(url))
			}
			time.Sleep(100 * time.Millisecond)
		}
		return fmt.Errorf("the running desktop instance did not publish its URL")
	}

	cfg, err := loadSettings(dir, role)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	key := randomKey()
	host := listener.Addr().String()
	base := "http://" + host
	link := base + "/?key=" + key
	if err := writePrivate(sessionPath, []byte(link)); err != nil {
		return err
	}
	defer os.Remove(sessionPath)
	port := listener.Addr().(*net.TCPAddr).Port

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	app := &desktop{
		role: role, dir: dir, binaries: filepath.Dir(program), program: program, cfg: cfg, cancel: cancel,
		ports:   desktopPorts(offset, cfg),
		offset:  offset,
		startup: []string{"--background", "--data-dir=" + dir, "--port-offset=" + strconv.Itoa(offset)},
	}
	srv := &http.Server{Handler: app.routes(host, key, "hgdesktop_"+strconv.Itoa(port)), ReadHeaderTimeout: 5 * time.Second}
	go app.supervisor(ctx)
	tray, err := startTray(ctx, role, program, link, base+"/api/tray?key="+key)
	if err != nil {
		log.Printf("could not start tray: %v", err)
	}
	if tray != nil {
		go func() {
			if err := tray.Wait(); err != nil && ctx.Err() == nil {
				log.Printf("tray stopped: %v", err)
			}
		}()
	}
	if !background {
		if err := openURL(link); err != nil {
			log.Print(err)
		}
	}
	go func() {
		<-ctx.Done()
		app.mu.Lock()
		app.quitting = true
		app.stopLocked()
		app.mu.Unlock()
		stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = srv.Shutdown(stopCtx)
	}()
	log.Printf("%s is listening on %s", role.name(), host)
	if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (app *desktop) routes(host, key, cookieName string) http.Handler {
	assets := ui.WebAssets()
	files := http.FileServerFS(assets)
	mux := http.NewServeMux()
	mux.Handle("GET /assets/", files)
	mux.Handle("GET /favicon.svg", files)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		page, err := fs.ReadFile(assets, "desktop.html")
		if err != nil {
			http.Error(w, "desktop frontend is unavailable; rebuild the web assets", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, _ *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()
		writeJSON(w, struct {
			settings
			Role        appRole `json:"role"`
			WebConsole  string  `json:"web_console"`
			ClusterPort int     `json:"cluster_port"`
		}{app.cfg, app.role, app.ports.webConsole(), app.ports.coordinator})
	})
	mux.HandleFunc("GET /api/status", app.status)
	mux.HandleFunc("GET /api/tray", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()
		writeJSON(w, map[string]string{"state": app.stateLocked()})
	})
	mux.HandleFunc("POST /api/tray", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		app.cancel()
	})
	mux.HandleFunc("POST /service", app.changeService)
	crossOrigin := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		provided := r.URL.Query().Get("key")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(key)) == 1 {
			if r.URL.Path == "/api/tray" {
				crossOrigin.ServeHTTP(w, r)
				return
			}
			if r.Method == http.MethodGet && r.URL.Path == "/" {
				// The control center listens on plain HTTP over loopback only,
				// so Secure would be inert here; the key is per-run and random.
				// #nosec G124 -- HttpOnly and SameSite=Strict are set.
				http.SetCookie(w, &http.Cookie{Name: cookieName, Value: key, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/"})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		cookie, err := r.Cookie(cookieName)
		if err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(key)) != 1 {
			http.Error(w, "open Hybrid-Grid from its tray icon", http.StatusUnauthorized)
			return
		}
		crossOrigin.ServeHTTP(w, r)
	})
}

func (app *desktop) changeService(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if r.PostForm.Has("role") {
		http.Error(w, "the app role is fixed at build time", http.StatusBadRequest)
		return
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	cfg := app.cfg
	switch r.PostForm.Get("action") {
	case "start":
		cfg.Consent = false
		if app.role == workerRole {
			cfg.Coordinator = strings.TrimSpace(r.PostForm.Get("coordinator"))
			cfg.Token = strings.TrimSpace(r.PostForm.Get("token"))
			cfg.Consent = r.PostForm.Get("consent") == "on"
		} else {
			var err error
			if cfg.CoordinatorPort, err = strconv.Atoi(r.PostForm.Get("coordinator_port")); err != nil {
				writeJSON(w, map[string]string{"error": "enter a valid gRPC port"})
				return
			}
			if cfg.OpsPort, err = strconv.Atoi(r.PostForm.Get("ops_port")); err != nil {
				writeJSON(w, map[string]string{"error": "enter a valid ops HTTP port"})
				return
			}
			if cfg.DashboardPort, err = strconv.Atoi(r.PostForm.Get("dashboard_port")); err != nil {
				writeJSON(w, map[string]string{"error": "enter a valid Web Console port"})
				return
			}
			cfg.ClusterToken = strings.TrimSpace(r.PostForm.Get("cluster_token"))
		}
		cfg.Enabled = true
	case "stop":
		cfg.Enabled, cfg.Consent = false, false
	default:
		http.Error(w, "invalid action", http.StatusBadRequest)
		return
	}
	if err := app.apply(cfg); err != nil {
		writeJSON(w, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}
