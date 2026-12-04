package cli_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/testenv"
)

// fakeAgentPipe makes `rc agent` listen with the default pipe security (the
// test user can connect) instead of the SYSTEM-only pipe, and serve fake.
func fakeAgentPipe(t *testing.T, fake desktop.Desktop) (gotPipe *string) {
	t.Helper()
	var name string
	t.Cleanup(cli.FakeAgent(func(pipe string) (net.Listener, error) {
		name = pipe
		return winio.ListenPipe(pipe, nil)
	}, fake))
	return &name
}

// `rc agent --pipe <name> --parent <pid>` serves the desktop on the pipe
// while its parent lives, and stops with its context.
func TestAgentCmd_ServesDesktopOnPipe(t *testing.T) {
	pipe := testenv.UniquePipe()
	got := fakeAgentPipe(t, &fakeDesk{})
	var stdout, stderr bytes.Buffer
	root := cli.NewRoot(&stdout, &stderr)
	root.SetArgs([]string{"agent", "--pipe", pipe, "--parent", strconv.Itoa(os.Getpid())})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	c := desktop.NewAgentClient(func(ctx context.Context) (net.Conn, error) { return winio.DialPipeContext(ctx, pipe) })
	var mons []desktop.Monitor
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if mons, err = c.Monitors(ctx); err == nil {
			break
		}
	}
	if err != nil || len(mons) != 1 || !mons[0].Primary {
		t.Fatalf("Monitors over the agent pipe = %+v, %v", mons, err)
	}
	if *got != pipe {
		t.Fatalf("agent listened on %q, want %q", *got, pipe)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not stop")
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("agent wrote output: %q %q", stdout.String(), stderr.String())
	}
}

// The agent exits by itself when its parent (the service) is gone.
func TestAgentCmd_ExitsWithoutParent(t *testing.T) {
	fakeAgentPipe(t, &fakeDesk{})
	root := cli.NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"agent", "--pipe", testenv.UniquePipe(), "--parent", "2147483632"})
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent kept running without its parent")
	}
}

// If the parent cannot be watched the agent exits rather than outlive the
// service (fail closed).
func TestAgentCmd_ExitsWhenParentWatchFails(t *testing.T) {
	fakeAgentPipe(t, &fakeDesk{})
	t.Cleanup(cli.FakeParentWait(func(context.Context, int) error {
		return errors.New("OpenProcess: access denied")
	}))
	root := cli.NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"agent", "--pipe", testenv.UniquePipe(), "--parent", strconv.Itoa(os.Getpid())})
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent kept running although its parent could not be watched")
	}
}

func TestAgentCmd_Hidden(t *testing.T) {
	var stdout bytes.Buffer
	root := cli.NewRoot(&stdout, &bytes.Buffer{})
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stdout.Bytes(), []byte("agent")) {
		t.Fatalf("rc --help lists the agent command:\n%s", stdout.String())
	}
}
