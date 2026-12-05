package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/config"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/testenv"
)

func TestServiceRun_ServesUntilCancelled(t *testing.T) {
	cfg := config.Default()
	cfg.Name = "Astro_Rig" // a Windows computer name: sanitized to astro-rig
	cfg.DataDir = t.TempDir()
	cfg.Port, cfg.ListenHost, cfg.DiscoveryPort = 0, "127.0.0.1", 0
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	pipe := testenv.UniquePipe()
	cfg.Pipe = pipe

	pr, pw := io.Pipe()
	var stderr bytes.Buffer
	root := cli.NewRoot(pw, &stderr)
	root.SetArgs([]string{"--json", "--data-dir", cfg.DataDir, "--pipe", pipe, "service", "run", "--no-firewall"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx); pw.Close() }()

	lines := bufio.NewScanner(pr)
	var started struct {
		Event, Name, Pipe string
	}
	if !lines.Scan() || json.Unmarshal(lines.Bytes(), &started) != nil || started.Event != "started" {
		t.Fatalf("first line %q (stderr %q)", lines.Text(), stderr.String())
	}
	if started.Name != "astro-rig" || started.Pipe != pipe {
		t.Fatalf("started = %+v", started)
	}

	hc := localapi.Dial(cfg)
	defer hc.CloseIdleConnections()
	resp, err := hc.Get("http://local/local/self")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("self: %s", resp.Status)
	}

	cancel() // Ctrl+C
	go func() { _, _ = io.Copy(io.Discard, pr) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("service run did not stop")
	}
}

// Under the SCM (faked) `service run` starts the node, logs to
// <DataDir>\service.log instead of stderr, and stops it on the SCM's stop.
func TestServiceRun_UnderSCMLogsToFile(t *testing.T) {
	cfg := config.Default()
	cfg.Name = "svc-rig"
	cfg.DataDir = t.TempDir()
	cfg.Port, cfg.ListenHost, cfg.DiscoveryPort = 0, "127.0.0.1", 0
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	pipe := testenv.UniquePipe()
	cfg.Pipe = pipe
	defer log.SetOutput(os.Stderr)

	type spawnCall struct {
		exe  string
		args []string
	}
	spawns := make(chan spawnCall, 16)
	var gotName string
	defer cli.FakeSCM(func(name string, start func(context.Context) (func() error, error), onSession func(uint32, uint32)) error {
		gotName = name
		if onSession == nil {
			t.Error("no onSession handler")
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop, err := start(ctx)
		if err != nil {
			return err
		}
		// The desktop helper is started for the console session with this
		// process as its parent, and session events reach the supervisor
		// without blocking the SCM.
		select {
		case c := <-spawns:
			exe, _ := os.Executable()
			if c.exe != exe || len(c.args) != 5 || c.args[0] != "agent" || c.args[1] != "--pipe" ||
				c.args[2] != `\\.\pipe\rigcontrol-agent-1` || c.args[3] != "--parent" || c.args[4] != strconv.Itoa(os.Getpid()) {
				t.Errorf("agent spawned as %q %q", c.exe, c.args)
			}
		case <-time.After(5 * time.Second):
			t.Error("the desktop helper was not started")
		}
		sessionDone := make(chan struct{})
		go func() { onSession(0x5 /* WTS_SESSION_LOGON */, 1); close(sessionDone) }()
		select {
		case <-sessionDone:
		case <-time.After(time.Second):
			t.Error("onSession blocked")
		}
		hc := localapi.Dial(cfg)
		defer hc.CloseIdleConnections()
		resp, err := hc.Get("http://local/local/self")
		if err != nil {
			t.Error(err)
		} else {
			resp.Body.Close()
		}
		cancel()
		return stop()
	})()
	defer cli.FakeAgentSpawn(func(exe string, args []string) (int, uint32, error) {
		spawns <- spawnCall{exe, args}
		return 0, 0, errors.New("tests never spawn the desktop helper")
	})()
	// The Installed-apps version is refreshed when the node starts; a failure
	// is only logged.
	refreshed := false
	defer cli.FakeAppsEntryRefresh(func(config.Config) error {
		refreshed = true
		return errors.New("registry says no")
	})()

	var stdout, stderr bytes.Buffer
	root := cli.NewRoot(&stdout, &stderr)
	root.SetArgs([]string{"--data-dir", cfg.DataDir, "--pipe", pipe, "service", "run", "--no-firewall"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if gotName != "RigControl" {
		t.Fatalf("service name %q", gotName)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("service mode wrote to the console: %q %q", stdout.String(), stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(cfg.DataDir, "service.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "svc-rig") || !strings.Contains(string(b), "started") || !strings.Contains(string(b), "stopped") {
		t.Fatalf("service.log = %q", b)
	}
	if !refreshed || !strings.Contains(string(b), "registry says no") {
		t.Fatalf("Installed-apps refresh: called %v, service.log = %q", refreshed, b)
	}
}
