//go:build windows

package winsvc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func uniquePipe() string {
	return fmt.Sprintf(`\\.\pipe\rc-winsvc-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
}

// dialAgent talks only to the agent it spawned: a pipe served by any other
// process (e.g. squatted by a user) is refused.
func TestDialAgent_ChecksServerPID(t *testing.T) {
	name := uniquePipe()
	ln, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dialAgent(ctx, name, os.Getpid())
	if err != nil {
		t.Fatalf("dial own pipe: %v", err)
	}
	c.Close()
	if c, err := dialAgent(ctx, name, os.Getpid()+4); err == nil {
		c.Close()
		t.Fatal("dial succeeded although another process serves the pipe")
	}
}

// The real agent pipe admits SYSTEM only, so the (non-SYSTEM) test user is
// refused.
func TestListenAgentPipe_SystemOnly(t *testing.T) {
	name := uniquePipe()
	ln, err := ListenAgentPipe(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := winio.DialPipeContext(ctx, name)
	if err == nil {
		c.Close()
		t.Fatal("non-SYSTEM user connected to the agent pipe")
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("dial err = %v, want access denied", err)
	}
}

func TestWaitProcess(t *testing.T) {
	// A running process (ourselves): returns when ctx ends.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := WaitProcess(ctx, os.Getpid()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitProcess(self) = %v, want deadline exceeded", err)
	}
	// A process that does not exist counts as exited.
	if err := WaitProcess(context.Background(), 0x7ffffff0); err != nil {
		t.Fatalf("WaitProcess(missing) = %v, want nil", err)
	}
}
