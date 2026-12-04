// Package config holds the RigControl node configuration.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// TransferConfig tunes file transfers.
type TransferConfig struct {
	SendLimitBps  int64 `json:"send_limit_bps"`
	LowIOPriority bool  `json:"low_io_priority"`
	Parallel      int   `json:"parallel"`
}

// Config is the node configuration persisted as config.json in DataDir.
type Config struct {
	Name          string         `json:"name"`
	DataDir       string         `json:"data_dir"`
	Pipe          string         `json:"pipe"`
	Port          int            `json:"port"`
	ListenHost    string         `json:"listen_host,omitempty"` // peer API bind address; "" = every interface
	DiscoveryPort int            `json:"discovery_port"`
	AllowCIDRs    []string       `json:"allow_cidrs"`
	Transfer      TransferConfig `json:"transfer"`
	AllowedSIDs   []string       `json:"allowed_sids"`
}

const fileName = "config.json"

func defaultDataDir() string {
	if d := os.Getenv("RC_DATA_DIR"); d != "" {
		return d
	}
	return BuiltinDataDir()
}

// BuiltinDataDir is the data directory used when neither --data-dir nor
// RC_DATA_DIR says otherwise (the Windows service sees no RC_DATA_DIR).
func BuiltinDataDir() string {
	if runtime.GOOS == "windows" {
		return `C:\ProgramData\RigControl`
	}
	return "/var/lib/rigcontrol"
}

// Default returns the built-in configuration.
func Default() Config {
	host, _ := os.Hostname()
	return Config{
		Name:          strings.ToLower(host),
		DataDir:       defaultDataDir(),
		Pipe:          "\\\\.\\pipe\\rigcontrol",
		Port:          47800,
		DiscoveryPort: 47801,
		Transfer:      TransferConfig{SendLimitBps: 0, LowIOPriority: true, Parallel: 4},
	}
}

// Load reads <dataDir>/config.json over Default(). A missing file yields the
// defaults with DataDir set to dataDir.
func Load(dataDir string) (Config, error) {
	c := Default()
	c.DataDir = dataDir
	b, err := os.ReadFile(filepath.Join(dataDir, fileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c, nil
		}
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.DataDir == "" {
		c.DataDir = dataDir
	}
	return c, nil
}

// Save writes the config to <DataDir>/config.json, creating DataDir if needed.
func (c Config) Save() error {
	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.DataDir, fileName), b, 0o644)
}
