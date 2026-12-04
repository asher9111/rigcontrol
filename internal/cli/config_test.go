package cli

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"

	"rigcontrol/internal/config"
)

func TestLoadConfig_AccessDeniedFallsBackToDefaults(t *testing.T) {
	old, oldW := readConfig, warnOut
	var buf bytes.Buffer
	readConfig = func(string) (config.Config, error) {
		return config.Config{}, &fs.PathError{Op: "open", Path: "config.json", Err: fs.ErrPermission}
	}
	warnOut = &buf
	t.Cleanup(func() { readConfig, warnOut = old, oldW })

	cfg, err := loadConfig(&Options{DataDir: `C:\data`, JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != `C:\data` || cfg.Pipe != config.Default().Pipe {
		t.Fatalf("cfg = %+v", cfg)
	}
	if n := strings.Count(buf.String(), "config_unreadable"); n != 1 {
		t.Fatalf("warnings = %q", buf.String())
	}
}
