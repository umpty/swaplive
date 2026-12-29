// Package server is the long running process: it listens, proxies and answers commands.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Defaults.
const (
	DefaultRoot   = "/var/lib/swaplive"
	DefaultSocket = "/run/swaplive/control.sock"
	DefaultBin    = "/usr/local/bin/swaplive"
	DefaultHTTP   = ":80"
	DefaultHTTPS  = ":443"
	DefaultShip   = "ship"
	configName    = "config.json"
)

// Config is written by install and read by serve.
type Config struct {
	Root     string `json:"root"`
	Bin      string `json:"bin"`
	Socket   string `json:"socket"`
	ShipUser string `json:"ship_user"`
	HTTP     string `json:"http"`
	HTTPS    string `json:"https"`
	AcmeCA   string `json:"acme_ca,omitempty"`
	Email    string `json:"acme_email,omitempty"`
	AcmeRoot string `json:"acme_root,omitempty"`
	Drain    int    `json:"drain,omitempty"`
}

// ErrNoConfig is returned when a root has no config.json.
var ErrNoConfig = errors.New("no config.json")

// ConfigPath is where the config of a root lies.
func ConfigPath(root string) string { return filepath.Join(root, configName) }

// LoadConfig reads the config of a root.
func LoadConfig(root string) (Config, error) {
	var config Config

	data, err := os.ReadFile(ConfigPath(root))
	if errors.Is(err, os.ErrNotExist) {
		return config, fmt.Errorf("%w in %s, run swaplive install first", ErrNoConfig, root)
	}

	if err != nil {
		return config, fmt.Errorf("read config: %w", err)
	}

	if err := json.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("parse config: %w", err)
	}

	return config, nil
}
