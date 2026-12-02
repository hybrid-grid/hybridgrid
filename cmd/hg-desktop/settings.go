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
	Role         string `json:"role"`
	Coordinator  string `json:"coordinator"`
	Token        string `json:"token"`
	ClusterToken string `json:"cluster_token"`
	WorkerID     string `json:"worker_id"`
	Enabled      bool   `json:"enabled"`
	Consent      bool   `json:"resource_consent"`
	Limit        int    `json:"limit_percent"`
}

func randomKey() string {
	var key [32]byte
	rand.Read(key[:])
	return hex.EncodeToString(key[:])
}

func loadSettings(dir string) (settings, error) {
	cfg := settings{Role: "worker", Coordinator: "127.0.0.1:9000", Limit: 80}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cfg, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, err
		}
	}
	if cfg.ClusterToken == "" {
		cfg.ClusterToken = randomKey()
	}
	if cfg.WorkerID == "" {
		host, _ := os.Hostname()
		cfg.WorkerID = "worker-" + strings.Split(host, ".")[0] + "-" + randomKey()[:8]
	}
	return cfg, nil
}

func (cfg settings) validate() error {
	if cfg.Role == "coordinator" {
		return nil
	}
	if cfg.Role != "worker" {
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
	if cfg.Limit < 1 || cfg.Limit > 100 {
		return fmt.Errorf("enter a CPU threshold between 1 and 100")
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
