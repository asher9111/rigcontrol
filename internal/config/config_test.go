package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefault_Values(t *testing.T) {
	c := Default()
	if c.Port != 47800 || c.DiscoveryPort != 47801 {
		t.Fatalf("ports = %d/%d", c.Port, c.DiscoveryPort)
	}
	if c.Transfer.Parallel != 4 || !c.Transfer.LowIOPriority || c.Transfer.SendLimitBps != 0 {
		t.Fatalf("transfer = %+v", c.Transfer)
	}
	if c.Name != strings.ToLower(c.Name) {
		t.Fatalf("name not lower-case: %q", c.Name)
	}
	if c.Pipe != "\\\\.\\pipe\\rigcontrol" {
		t.Fatalf("pipe = %q", c.Pipe)
	}
}

func TestLoad_OverlaysFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"port":5000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 5000 || c.DiscoveryPort != 47801 {
		t.Fatalf("got %d/%d", c.Port, c.DiscoveryPort)
	}
	if c.DataDir != dir {
		t.Fatalf("DataDir = %q", c.DataDir)
	}
}

func TestLoad_MissingFile(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != dir || c.Port != 47800 {
		t.Fatalf("got %+v", c)
	}
}

func TestSaveLoad_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	c := Default()
	c.DataDir = dir
	c.Name = "rig1"
	c.Port = 6000
	c.AllowCIDRs = []string{"192.168.1.0/24"}
	c.AllowedSIDs = []string{"S-1-5-21-1"}
	c.Transfer.SendLimitBps = 1000
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "rig1" || got.Port != 6000 || got.Transfer.SendLimitBps != 1000 ||
		len(got.AllowCIDRs) != 1 || len(got.AllowedSIDs) != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RC_DATA_DIR", dir)
	c, unreadable, err := Resolve("", "")
	if err != nil || unreadable || c.DataDir != dir {
		t.Fatalf("RC_DATA_DIR: %+v %v %v", c, unreadable, err)
	}
	c, _, err = Resolve(dir, `\.\pipe\other`)
	if err != nil || c.Pipe != `\.\pipe\other` {
		t.Fatalf("pipe override: %+v %v", c, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = Resolve(dir, ""); err == nil || !strings.HasPrefix(err.Error(), "config: ") {
		t.Fatalf("corrupt: %v", err)
	}
}

func TestResolve_PermissionFallback(t *testing.T) {
	old := load
	t.Cleanup(func() { load = old })
	load = func(string) (Config, error) { return Config{}, fs.ErrPermission }
	c, unreadable, err := Resolve("X:/d", `\.\pipe\p`)
	if err != nil || !unreadable || c.DataDir != "X:/d" || c.Pipe != `\.\pipe\p` || c.Port != 47800 {
		t.Fatalf("%+v %v %v", c, unreadable, err)
	}
}
