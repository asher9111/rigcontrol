//go:build windows

package session

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// TestMain makes sure no test ever changes a real window station or desktop
// ACL: the grant is a no-op unless a test injects its own fake.
func TestMain(m *testing.M) {
	grantStationAccess = func(*windows.SID) error { return nil }
	os.Exit(m.Run())
}

// fakeWTS replaces the injectable Windows hooks for one test. The fakes never
// touch real sessions; tests never call WTSQueryUserToken or
// CreateProcessAsUser for real.
func fakeWTS(t *testing.T, system bool, session uint32, query func(uint32) (windows.Token, error)) {
	t.Helper()
	oldSys, oldSess, oldQuery := runningAsSystem, activeConsoleSessionID, queryUserToken
	t.Cleanup(func() { runningAsSystem, activeConsoleSessionID, queryUserToken = oldSys, oldSess, oldQuery })
	runningAsSystem = func() bool { return system }
	activeConsoleSessionID = func() uint32 { return session }
	if query == nil {
		query = func(uint32) (windows.Token, error) {
			t.Error("queryUserToken must not be called")
			return 0, windows.ERROR_NO_TOKEN
		}
	}
	queryUserToken = query
}

// ownToken returns a duplicate-able handle to this test process's own token,
// standing in for the logged-in user's token.
func ownToken(t *testing.T) windows.Token {
	t.Helper()
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE|windows.TOKEN_IMPERSONATE, &tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

func tokenClosed(tok windows.Token) bool {
	_, err := tok.GetTokenUser()
	return errors.Is(err, windows.ERROR_INVALID_HANDLE)
}

func TestActiveSession(t *testing.T) {
	fakeWTS(t, true, 0xFFFFFFFF, nil)
	if _, ok := ActiveSession(); ok {
		t.Fatal("0xFFFFFFFF must mean no active session")
	}
	activeConsoleSessionID = func() uint32 { return 3 }
	if id, ok := ActiveSession(); !ok || id != 3 {
		t.Fatalf("ActiveSession = %d, %v; want 3, true", id, ok)
	}
}

func TestUserToken_NoSession(t *testing.T) {
	t.Run("no active console session", func(t *testing.T) {
		fakeWTS(t, true, 0xFFFFFFFF, nil)
		if _, err := userToken(); !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("userToken err = %v, want ErrNoUserSession", err)
		}
		_, err := NewWTS().StartAsUser([]string{"notepad.exe"}, "")
		if !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("StartAsUser err = %v, want ErrNoUserSession", err)
		}
		cmd := exec.Command("whoami")
		cleanup, err := NewWTS().PrepareUserCmd(cmd)
		if !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("PrepareUserCmd err = %v, want ErrNoUserSession", err)
		}
		cleanup() // never nil
		if cmd.SysProcAttr != nil || cmd.Env != nil {
			t.Fatal("PrepareUserCmd changed the command on failure")
		}
	})
	t.Run("ERROR_NO_TOKEN", func(t *testing.T) {
		var asked uint32
		fakeWTS(t, true, 2, func(id uint32) (windows.Token, error) {
			asked = id
			return 0, windows.ERROR_NO_TOKEN
		})
		if _, err := userToken(); !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("userToken err = %v, want ErrNoUserSession", err)
		}
		if asked != 2 {
			t.Fatalf("queried session %d, want the active one (2)", asked)
		}
		if _, err := NewWTS().PrepareUserCmd(exec.Command("whoami")); !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("PrepareUserCmd err = %v, want ErrNoUserSession", err)
		}
	})
	t.Run("other errors are not ErrNoUserSession", func(t *testing.T) {
		fakeWTS(t, true, 2, func(uint32) (windows.Token, error) {
			return 0, windows.ERROR_PRIVILEGE_NOT_HELD
		})
		_, err := userToken()
		if err == nil || errors.Is(err, ErrNoUserSession) || !errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Fatalf("userToken err = %v, want wrapped ERROR_PRIVILEGE_NOT_HELD", err)
		}
	})
}

func TestStartAsUser_NotServiceError(t *testing.T) {
	fakeWTS(t, false, 1, nil)
	if _, err := NewWTS().StartAsUser([]string{"notepad.exe"}, ""); !errors.Is(err, ErrNotService) {
		t.Fatalf("StartAsUser err = %v, want ErrNotService", err)
	}
	if _, err := NewWTS().PrepareUserCmd(exec.Command("whoami")); !errors.Is(err, ErrNotService) {
		t.Fatalf("PrepareUserCmd err = %v, want ErrNotService", err)
	}
	if _, _, err := SpawnAgent(`C:\rc.exe`, []string{"agent"}); !errors.Is(err, ErrNotService) {
		t.Fatalf("SpawnAgent err = %v, want ErrNotService", err)
	}
}

func TestStartAsUser_EmptyArgv(t *testing.T) {
	fakeWTS(t, true, 1, nil)
	if _, err := NewWTS().StartAsUser(nil, ""); err == nil {
		t.Fatal("StartAsUser(nil) succeeded")
	}
}

// PrepareUserCmd only sets fields; the command is never started (starting it
// would call CreateProcessAsUser).
func TestPrepareUserCmd_MergesSysProcAttrAndEnv(t *testing.T) {
	tok := ownToken(t)
	fakeWTS(t, true, 1, func(uint32) (windows.Token, error) { return tok, nil })

	cmd := exec.Command("whoami")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Env = []string{"RC_TEST_ONLY=caller", "path=caller-path"}

	cleanup, err := NewWTS().PrepareUserCmd(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.SysProcAttr.Token != syscall.Token(tok) {
		t.Fatalf("Token = %v, want %v", cmd.SysProcAttr.Token, tok)
	}
	if !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags != windows.CREATE_NO_WINDOW {
		t.Fatalf("caller's SysProcAttr fields lost: %+v", cmd.SysProcAttr)
	}

	tokEnv, err := tok.Environ(false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, kv := range cmd.Env {
		k, v := splitEnv(kv)
		got[strings.ToUpper(k)] = append(got[strings.ToUpper(k)], v)
	}
	if v := got["RC_TEST_ONLY"]; len(v) != 1 || v[0] != "caller" {
		t.Fatalf("RC_TEST_ONLY = %q, want [caller]", v)
	}
	if v := got["PATH"]; len(v) != 1 || v[0] != "caller-path" {
		t.Fatalf("PATH = %q, want the caller's value only (case-insensitive override)", v)
	}
	for _, kv := range tokEnv {
		k, v := splitEnv(kv)
		uk := strings.ToUpper(k)
		if uk == "PATH" || uk == "RC_TEST_ONLY" {
			continue
		}
		if g := got[uk]; len(g) != 1 || g[0] != v {
			t.Fatalf("token env %s = %q, want [%q]", k, g, v)
		}
	}

	cleanup()
	if !tokenClosed(tok) {
		t.Fatal("cleanup did not close the token")
	}
	cleanup() // safe twice
}

func TestPrepareUserCmd_NilSysProcAttrAndEnv(t *testing.T) {
	tok := ownToken(t)
	fakeWTS(t, true, 1, func(uint32) (windows.Token, error) { return tok, nil })

	cmd := exec.Command("whoami")
	cleanup, err := NewWTS().PrepareUserCmd(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Token != syscall.Token(tok) {
		t.Fatalf("SysProcAttr = %+v, want Token set", cmd.SysProcAttr)
	}
	tokEnv, err := tok.Environ(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmd.Env) != len(tokEnv) {
		t.Fatalf("Env has %d entries, want the token's %d", len(cmd.Env), len(tokEnv))
	}
}

// fakeGrant replaces the window-station grant (tests never touch a real
// window station ACL) and clears the per-SID cache.
func fakeGrant(t *testing.T, grant func(*windows.SID) error) {
	t.Helper()
	old := grantStationAccess
	grantedSIDs.Clear()
	t.Cleanup(func() { grantStationAccess = old; grantedSIDs.Clear() })
	grantStationAccess = grant
}

// expectedLogonSID independently finds the token's logon SID (or its user SID).
func expectedLogonSID(t *testing.T, tok windows.Token) string {
	t.Helper()
	groups, err := tok.GetTokenGroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_LOGON_ID == windows.SE_GROUP_LOGON_ID {
			return g.Sid.String()
		}
	}
	u, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid.String()
}

func TestPrepareUserCmd_GrantsStationAccessOnce(t *testing.T) {
	var calls []string
	fakeGrant(t, func(sid *windows.SID) error {
		calls = append(calls, sid.String())
		return nil
	})
	want := expectedLogonSID(t, ownToken(t))
	for i := 0; i < 3; i++ {
		tok := ownToken(t)
		fakeWTS(t, true, 1, func(uint32) (windows.Token, error) { return tok, nil })
		cleanup, err := NewWTS().PrepareUserCmd(exec.Command("whoami"))
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
	}
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("grant calls = %q, want exactly [%s]", calls, want)
	}
}

func TestPrepareUserCmd_GrantFailure(t *testing.T) {
	boom := errors.New("boom")
	n := 0
	fakeGrant(t, func(*windows.SID) error { n++; return boom })
	for i := 0; i < 2; i++ {
		tok := ownToken(t)
		fakeWTS(t, true, 1, func(uint32) (windows.Token, error) { return tok, nil })
		cmd := exec.Command("whoami")
		_, err := NewWTS().PrepareUserCmd(cmd)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want boom", err)
		}
		if cmd.SysProcAttr != nil || cmd.Env != nil {
			t.Fatal("PrepareUserCmd changed the command on failure")
		}
		if !tokenClosed(tok) {
			t.Fatal("token not closed on failure")
		}
	}
	if n != 2 {
		t.Fatalf("grant called %d times, want 2 (failures are not cached)", n)
	}
}

func TestMergeEnv(t *testing.T) {
	base := []string{"=C:=C:\\", "A=1", "Path=base", "B=2"}
	over := []string{"PATH=over", "C=3", "=C:=D:\\"}
	got := mergeEnv(base, over)
	want := []string{"A=1", "B=2", "PATH=over", "C=3", "=C:=D:\\"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("mergeEnv = %q, want %q", got, want)
	}
}
