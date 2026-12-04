//go:build windows

package localapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func testPipe(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf(`\\.\pipe\rigcontrol-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	ln, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	return name
}

func ownerIs(sid string) func(windows.Handle) (string, error) {
	return func(windows.Handle) (string, error) { return sid, nil }
}

func TestDial_RejectsUntrustedServer(t *testing.T) {
	pipe := testPipe(t)
	for name, owner := range map[string]func(windows.Handle) (string, error){
		"other user":   ownerIs("S-1-5-21-1-2-3-1001"),
		"lookup error": func(windows.Handle) (string, error) { return "", errors.New("denied") },
	} {
		c, err := dialVerified(context.Background(), pipe, owner)
		if !errors.Is(err, ErrUntrustedServer) || c != nil {
			t.Errorf("%s: conn=%v err=%v, want ErrUntrustedServer", name, c, err)
		}
	}
}

func TestDial_AcceptsTrustedOwners(t *testing.T) {
	pipe := testPipe(t)
	self, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{self, "S-1-5-18", "S-1-5-32-544"} {
		c, err := dialVerified(context.Background(), pipe, ownerIs(sid))
		if err != nil {
			t.Errorf("owner %s: %v", sid, err)
			continue
		}
		c.Close()
	}
}

func TestDial_AcceptsSameUser(t *testing.T) {
	// Real owner lookup against a pipe this process created: the owner is
	// the process's default owner (own SID, or Administrators if elevated).
	pipe := testPipe(t)
	c, err := dialVerified(context.Background(), pipe, pipeOwner)
	if err != nil {
		t.Fatalf("own pipe rejected: %v", err)
	}
	c.Close()
}

func TestCallerNameCached(t *testing.T) {
	var n atomic.Int32
	old := lookupAccount
	lookupAccount = func(*windows.SID) string { n.Add(1); return "acct" }
	t.Cleanup(func() { lookupAccount = old; names.Clear() })
	names.Clear()

	sid, _ := windows.StringToSid("S-1-5-21-1-2-3-1001")
	other, _ := windows.StringToSid("S-1-5-21-1-2-3-1002")
	for i := 0; i < 5; i++ {
		if got := accountName(sid); got != "acct" {
			t.Fatalf("name = %q", got)
		}
	}
	accountName(other)
	if n.Load() != 2 {
		t.Fatalf("lookups = %d, want 2 (once per SID)", n.Load())
	}
}

