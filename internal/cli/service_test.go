package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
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
