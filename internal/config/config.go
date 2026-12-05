// Package config holds the RigControl node configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	// SASPolicyPrev is the SoftwareSASGeneration policy value before
	// `rc service install` changed it (-1: it did not exist); nil: nothing
	// recorded. Uninstall restores it.
	SASPolicyPrev *int `json:"sas_policy_prev,omitempty"`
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

// load is a seam for tests.
var load = Load

// Resolve reads the node configuration the way the CLI does: dataDir, else
// RC_DATA_DIR or the built-in data directory; pipe, when set, overrides the
// config's pipe. When config.json exists but this account may not read it,
// the defaults (which still find the control pipe) are returned with
// unreadable set.
func Resolve(dataDir, pipe string) (cfg Config, unreadable bool, err error) {
	return ResolveWith(load, dataDir, pipe)
}

// ResolveWith is Resolve reading the file with read instead of Load (a seam
// for callers that test the unreadable case).
func ResolveWith(read func(dataDir string) (Config, error), dataDir, pipe string) (cfg Config, unreadable bool, err error) {
	if dataDir == "" {
		dataDir = Default().DataDir
	}
	cfg, err = read(dataDir)
	if errors.Is(err, fs.ErrPermission) {
		cfg = Default()
		cfg.DataDir = dataDir
		unreadable, err = true, nil
	} else if err != nil {
		return cfg, false, fmt.Errorf("config: %w", err)
	}
	if pipe != "" {
		cfg.Pipe = pipe
	}
	return cfg, unreadable, nil
}
