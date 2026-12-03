package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type settings struct {
	Coordinator     string `json:"coordinator"`
	Token           string `json:"token"`
	ClusterToken    string `json:"cluster_token"`
	CoordinatorPort int    `json:"coordinator_port"`
	OpsPort         int    `json:"ops_port"`
	DashboardPort   int    `json:"dashboard_port"`
	WorkerID        string `json:"worker_id"`
	Enabled         bool   `json:"enabled"`
	Consent         bool   `json:"resource_consent"`
}

func defaultSettings(role appRole) settings {
	cfg := settings{CoordinatorPort: 9000, OpsPort: 8080, DashboardPort: 2604}
	if role == workerRole {
		cfg.Coordinator = "127.0.0.1:9000"
	}
	return cfg
}

func randomKey() string {
	var key [32]byte
	rand.Read(key[:])
	return hex.EncodeToString(key[:])
}

func loadSettings(dir string, role appRole) (settings, error) {
	cfg := defaultSettings(role)
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cfg, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, err
		}
	}
	if cfg.Coordinator == "" && role == workerRole {
		cfg.Coordinator = "127.0.0.1:9000"
	}
	if role == coordinatorRole && cfg.ClusterToken == "" {
		cfg.ClusterToken = randomKey()
	}
	if role == workerRole && cfg.WorkerID == "" {
		host, _ := os.Hostname()
		cfg.WorkerID = "worker-" + strings.Split(host, ".")[0] + "-" + randomKey()[:8]
	}
	return cfg, nil
}

func (cfg settings) validate(role appRole) error {
	if role == coordinatorRole {
		for name, port := range map[string]int{"gRPC": cfg.CoordinatorPort, "ops HTTP": cfg.OpsPort, "Web Console": cfg.DashboardPort} {
			if port < 1 || port > 65535 {
				return fmt.Errorf("%s port must be between 1 and 65535", name)
			}
		}
		if cfg.CoordinatorPort == cfg.OpsPort || cfg.CoordinatorPort == cfg.DashboardPort || cfg.OpsPort == cfg.DashboardPort {
			return fmt.Errorf("gRPC, ops HTTP and Web Console ports must be different")
		}
		if strings.TrimSpace(cfg.ClusterToken) == "" {
			return fmt.Errorf("enter a cluster token")
		}
		return nil
	}
	if role != workerRole {
		return fmt.Errorf("invalid role")
	}
	if !cfg.Consent {
		return fmt.Errorf("select the resource-sharing checkbox before starting the worker")
	}
	host, port, err := net.SplitHostPort(cfg.Coordinator)
	number, numberErr := strconv.Atoi(port)
	if err != nil || host == "" || numberErr != nil || number < 1 || number > 65535 {
		return fmt.Errorf("enter a coordinator address with a port, for example 192.168.1.20:9000")
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return fmt.Errorf("enter the cluster token from your coordinator")
	}
	return nil
}

func writePrivate(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".hybridgrid-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func saveSettings(dir string, cfg settings) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(filepath.Join(dir, "settings.json"), raw)
}
