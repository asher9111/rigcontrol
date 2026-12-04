//go:build windows

package localapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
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

func TestBuildPipeSDDL(t *testing.T) {
	got, err := buildPipeSDDL([]string{"S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002"}, "S-1-5-21-1-2-3-1002")
	if err != nil {
		t.Fatal(err)
	}
	want := "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x12019b;;;S-1-5-21-1-2-3-1001)(A;;GA;;;S-1-5-21-1-2-3-1002)"
	if got != want {
		t.Fatalf("sddl = %s\nwant   %s", got, want)
	}
	if _, err := windows.SecurityDescriptorFromString(got); err != nil {
		t.Fatal(err)
	}
	// The running account always gets full access, even if not allowed.
	got, err = buildPipeSDDL([]string{"S-1-5-21-1-2-3-1001"}, "S-1-5-21-1-2-3-1002")
	if err != nil || !strings.HasSuffix(got, "(A;;0x12019b;;;S-1-5-21-1-2-3-1001)(A;;GA;;;S-1-5-21-1-2-3-1002)") {
		t.Fatalf("self omitted: %s %v", got, err)
	}
	if _, err := buildPipeSDDL([]string{"nonsense"}, "x"); err == nil {
		t.Fatal("invalid SID accepted")
	}
	if 0x12019b&0x4 != 0 {
		t.Fatal("client mask includes FILE_CREATE_PIPE_INSTANCE")
	}
}

// createInstance opens another instance of an existing pipe (no
// FILE_FLAG_FIRST_PIPE_INSTANCE), which needs FILE_CREATE_PIPE_INSTANCE.
func createInstance(name string) error {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	h, err := windows.CreateNamedPipe(p, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE, windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, nil)
	if err != nil {
		return err
	}
	windows.CloseHandle(h)
	return nil
}

// A principal granted only the client mask cannot create a second instance
// of the pipe. Arranged without a second account: the SD treats this
// process's user as a client, not as the owner-account. Skipped when
// elevated (Administrators gets GA). The control case (self gets GA) proves
// the failure is the missing access, not something else.
func TestListen_ClientCannotCreateInstance(t *testing.T) {
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("elevated token holds Administrators (full access to the pipe)")
	}
	self, _ := currentUserSID()
	for _, tc := range []struct {
		asSelf  string
		allowed bool
	}{{"S-1-5-21-0-0-0-1", false}, {self, true}} {
		sd, err := buildPipeSDDL([]string{self}, tc.asSelf)
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf(`\\.\pipe\rigcontrol-test-inst-%d-%d`, os.Getpid(), time.Now().UnixNano())
		first, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: sd})
		if err != nil {
			t.Fatal(err)
		}
		err = createInstance(name)
		first.Close()
		if tc.allowed && err != nil {
			t.Errorf("full-access user cannot create an instance: %v", err)
		}
		if !tc.allowed && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("client-only user: err = %v, want access denied", err)
		}
	}
}
