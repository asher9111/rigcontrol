//go:build windows

package session

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fakeWTS replaces the injectable Windows hooks for one test. Tests never
// call WTSQueryUserToken or CreateProcessAsUser for real.
func fakeWTS(t *testing.T, system bool, session uint32, query func(uint32) (windows.Token, error)) {
	t.Helper()
	oldSys, oldSess, oldQuery, oldCreate := runningAsSystem, activeConsoleSessionID, queryUserToken, createProcessAsUser
	t.Cleanup(func() {
		runningAsSystem, activeConsoleSessionID, queryUserToken, createProcessAsUser = oldSys, oldSess, oldQuery, oldCreate
	})
	runningAsSystem = func() bool { return system }
	activeConsoleSessionID = func() uint32 { return session }
	if query == nil {
		query = func(uint32) (windows.Token, error) {
			t.Error("queryUserToken must not be called")
			return 0, windows.ERROR_NO_TOKEN
		}
	}
	queryUserToken = query
	createProcessAsUser = func(windows.Token, *uint16, *uint16, *windows.SecurityAttributes, *windows.SecurityAttributes,
		bool, uint32, *uint16, *uint16, *windows.StartupInfo, *windows.ProcessInformation) error {
		t.Error("createProcessAsUser must not be called")
		return errors.New("unexpected create")
	}
}

// ownToken opens this test process's own token, standing in for the user's.
// The code under test closes it.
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

// withOwnToken makes the active session's "user token" this process's token.
func withOwnToken(t *testing.T) windows.Token {
	t.Helper()
	tok := ownToken(t)
	fakeWTS(t, true, 1, func(uint32) (windows.Token, error) { return tok, nil })
	return tok
}

// createCurrentUser stands in for CreateProcessAsUser with a plain
// CreateProcess as the current user (CREATE_NO_WINDOW is in the flags, so no
// console window appears).
func createCurrentUser(_ windows.Token, app, cmd *uint16, ps, ts *windows.SecurityAttributes, inherit bool,
	flags uint32, env, dir *uint16, si *windows.StartupInfo, pi *windows.ProcessInformation) error {
	return windows.CreateProcess(app, cmd, ps, ts, inherit, flags, env, dir, si, pi)
}

func envBlockStrings(p *uint16) []string {
	var out []string
	for *p != 0 {
		var s []uint16
		for *p != 0 {
			s = append(s, *p)
			p = (*uint16)(unsafe.Add(unsafe.Pointer(p), 2))
		}
		out = append(out, windows.UTF16ToString(s))
		p = (*uint16)(unsafe.Add(unsafe.Pointer(p), 2))
	}
	return out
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
	check := func(t *testing.T) {
		t.Helper()
		if _, err := userToken(); !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("userToken err = %v, want ErrNoUserSession", err)
		}
		if _, err := NewWTS().StartAsUser([]string{"notepad.exe"}, ""); !errors.Is(err, ErrNoUserSession) {
			t.Fatalf("StartAsUser err = %v, want ErrNoUserSession", err)
		}
		if p, err := NewWTS().StartUser(UserSpec{Argv: []string{"whoami"}}); !errors.Is(err, ErrNoUserSession) || p != nil {
			t.Fatalf("StartUser = %v, %v; want nil, ErrNoUserSession", p, err)
		}
	}
	t.Run("no active console session", func(t *testing.T) {
		fakeWTS(t, true, 0xFFFFFFFF, nil)
		check(t)
	})
	t.Run("ERROR_NO_TOKEN", func(t *testing.T) {
		var asked []uint32
		fakeWTS(t, true, 2, func(id uint32) (windows.Token, error) {
			asked = append(asked, id)
			return 0, windows.ERROR_NO_TOKEN
		})
		check(t)
		for _, id := range asked {
			if id != 2 {
				t.Fatalf("queried session %d, want the active one (2)", id)
			}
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

func TestUserLoggedIn(t *testing.T) {
	t.Run("logon screen: console session but no token", func(t *testing.T) {
		fakeWTS(t, true, 2, func(uint32) (windows.Token, error) { return 0, windows.ERROR_NO_TOKEN })
		if UserLoggedIn() {
			t.Fatal("no token means nobody is logged in")
		}
	})
	t.Run("no console session", func(t *testing.T) {
		fakeWTS(t, true, 0xFFFFFFFF, nil)
		if UserLoggedIn() {
			t.Fatal("no session means nobody is logged in")
		}
	})
	t.Run("token present", func(t *testing.T) {
		fakeWTS(t, true, 2, func(uint32) (windows.Token, error) { return 0, nil })
		if !UserLoggedIn() {
			t.Fatal("token means logged in")
		}
	})
}

func TestStartAsUser_NotServiceError(t *testing.T) {
	fakeWTS(t, false, 1, nil)
	if _, err := NewWTS().StartAsUser([]string{"notepad.exe"}, ""); !errors.Is(err, ErrNotService) {
		t.Fatalf("StartAsUser err = %v, want ErrNotService", err)
	}
	if p, err := NewWTS().StartUser(UserSpec{Argv: []string{"whoami"}}); !errors.Is(err, ErrNotService) || p != nil {
		t.Fatalf("StartUser = %v, %v; want nil, ErrNotService", p, err)
	}
	if _, _, err := SpawnAgent(`C:\rc.exe`, []string{"agent"}); !errors.Is(err, ErrNotService) {
		t.Fatalf("SpawnAgent err = %v, want ErrNotService", err)
	}
}

func TestStart_EmptyArgv(t *testing.T) {
	fakeWTS(t, true, 1, nil)
	if _, err := NewWTS().StartAsUser(nil, ""); err == nil {
		t.Fatal("StartAsUser(nil) succeeded")
	}
	if _, err := NewWTS().StartUser(UserSpec{}); err == nil {
		t.Fatal("StartUser(empty) succeeded")
	}
}

func TestStartUser_NotFoundOnUserPath(t *testing.T) {
	tok := withOwnToken(t)
	_, err := NewWTS().StartUser(UserSpec{Argv: []string{"rc-no-such-program-xyz"}})
	if err == nil || !strings.Contains(err.Error(), "rc-no-such-program-xyz") {
		t.Fatalf("err = %v, want not found", err)
	}
	if !tokenClosed(tok) {
		t.Fatal("token not closed")
	}
}

// The fake create records what StartUser passes and fails, so nothing runs.
func TestStartUser_CreateArguments(t *testing.T) {
	tok := withOwnToken(t)
	var (
		app, cmdLine, desktop, dir string
		flags                      uint32
		inherit, haveStd, haveAL   bool
		cb                         uint32
		env                        []string
	)
	createProcessAsUser = func(gotTok windows.Token, a, c *uint16, _, _ *windows.SecurityAttributes, inh bool,
		f uint32, e, d *uint16, si *windows.StartupInfo, _ *windows.ProcessInformation) error {
		if gotTok != tok {
			t.Errorf("token = %v, want the user token %v", gotTok, tok)
		}
		app, cmdLine, dir = windows.UTF16PtrToString(a), windows.UTF16PtrToString(c), windows.UTF16PtrToString(d)
		desktop = windows.UTF16PtrToString(si.Desktop)
		flags, inherit, cb = f, inh, si.Cb
		haveStd = si.Flags&windows.STARTF_USESTDHANDLES != 0 && si.StdInput != 0 && si.StdOutput != 0 && si.StdErr != 0
		haveAL = (*windows.StartupInfoEx)(unsafe.Pointer(si)).ProcThreadAttributeList != nil
		env = envBlockStrings(e)
		return errors.New("fake create")
	}
	cwd := t.TempDir()
	_, err := NewWTS().StartUser(UserSpec{
		Argv: []string{"cmd", "/c", "echo", "a b"},
		Cwd:  cwd,
		Env:  []string{"RC_TEST_EXTRA=1", "path=" + `C:\Windows\System32`},
	})
	if err == nil || !strings.Contains(err.Error(), "fake create") {
		t.Fatalf("err = %v, want the fake's error", err)
	}
	if !tokenClosed(tok) {
		t.Fatal("token not closed")
	}
	if !strings.EqualFold(app, `C:\Windows\System32\cmd.exe`) {
		t.Errorf("app = %q, want cmd.exe resolved on the user's PATH", app)
	}
	if cmdLine != `cmd /c echo "a b"` {
		t.Errorf("command line = %q", cmdLine)
	}
	if dir != cwd || desktop != `winsta0\default` {
		t.Errorf("dir = %q, desktop = %q", dir, desktop)
	}
	want := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT)
	if flags != want || !inherit || !haveStd || !haveAL || cb != uint32(unsafe.Sizeof(windows.StartupInfoEx{})) {
		t.Errorf("flags = %#x (want %#x), inherit = %v, std handles = %v, attribute list = %v, cb = %d",
			flags, want, inherit, haveStd, haveAL, cb)
	}
	var extra, paths int
	for _, kv := range env {
		if kv == "RC_TEST_EXTRA=1" {
			extra++
		}
		if k, v := splitEnv(kv); strings.EqualFold(k, "PATH") {
			paths++
			if v != `C:\Windows\System32` {
				t.Errorf("PATH = %q, want the caller's", v)
			}
		}
	}
	if extra != 1 || paths != 1 || len(env) < 5 {
		t.Errorf("env = %q", env)
	}
	if s := sortEnv(env); strings.Join(s, "\x00") != strings.Join(env, "\x00") {
		t.Errorf("environment block is not sorted: %q", env)
	}
}

// syncBuffer is a bytes.Buffer safe for the copier goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func startCurrentUser(t *testing.T, argv ...string) (UserProcess, *syncBuffer, *syncBuffer) {
	t.Helper()
	var out, errb syncBuffer
	return startSpec(t, UserSpec{Argv: argv, Stdout: &out, Stderr: &errb}), &out, &errb
}

// startSpec runs spec as the current user through the createProcessAsUser
// seam; the process tree is killed and closed at cleanup.
func startSpec(t *testing.T, spec UserSpec) UserProcess {
	t.Helper()
	withOwnToken(t)
	createProcessAsUser = createCurrentUser
	p, err := NewWTS().StartUser(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Kill(); p.Close() })
	return p
}

// blockingWriter blocks every Write until release is closed.
type blockingWriter struct{ release chan struct{} }

func (w blockingWriter) Write(b []byte) (int, error) {
	<-w.release
	return len(b), nil
}

func shortWaitDelay(t *testing.T) {
	old := waitDelay
	waitDelay = 300 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })
}

// A Stdout that never returns must not hold Wait beyond waitDelay.
func TestStartUser_WaitWithBlockedWriter(t *testing.T) {
	shortWaitDelay(t)
	w := blockingWriter{release: make(chan struct{})}
	p := startSpec(t, UserSpec{Argv: []string{"cmd", "/c", "echo hi"}, Stdout: w})
	t.Cleanup(func() { close(w.release) }) // runs before startSpec's cleanup

	done := make(chan struct{})
	go func() { p.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Wait blocked behind a stuck Stdout writer")
	}
}

func TestStartUser_OutputAndExitCode(t *testing.T) {
	p, out, errb := startCurrentUser(t, "cmd", "/c", "echo out& echo err 1>&2& exit /b 3")
	if p.Pid() <= 0 {
		t.Fatalf("pid = %d", p.Pid())
	}
	code, err := p.Wait()
	if err != nil || code != 3 {
		t.Fatalf("Wait = %d, %v; want 3, nil", code, err)
	}
	if strings.TrimSpace(out.String()) != "out" || strings.TrimSpace(errb.String()) != "err" {
		t.Fatalf("stdout = %q, stderr = %q", out.String(), errb.String())
	}
	p.Close()
	p.Close() // idempotent
	if err := p.Kill(); err == nil {
		t.Fatal("Kill after Close succeeded")
	}
}

func TestStartUser_KillEndsTree(t *testing.T) {
	p, _, _ := startCurrentUser(t, "cmd", "/c", "ping -n 30 127.0.0.1 >nul")
	time.Sleep(300 * time.Millisecond)
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { p.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return after Kill")
	}
}

// A grandchild holding the output pipe must not hang Wait beyond waitDelay.
func TestStartUser_WaitDelay(t *testing.T) {
	shortWaitDelay(t)
	p, _, _ := startCurrentUser(t, "cmd", "/c", "start /b ping -n 20 127.0.0.1")
	start := time.Now()
	code, err := p.Wait()
	if err != nil || code != 0 {
		t.Fatalf("Wait = %d, %v", code, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Wait took %v with a grandchild holding the pipe", d)
	}
	// The grandchild still holds the pipes; Close must release the copiers.
	up := p.(*userProc)
	select {
	case <-up.copied:
		t.Fatal("copiers finished although ping still holds the pipe")
	default:
	}
	p.Close()
	select {
	case <-up.copied:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not release the output copiers")
	}
}

// When the job can't hold the child (cross-session on the real rig), Kill
// walks the process tree instead.
func TestStartUser_TreeKillFallback(t *testing.T) {
	old := assignToJob
	assignToJob = func(windows.Handle, windows.Handle) error { return windows.ERROR_ACCESS_DENIED }
	t.Cleanup(func() { assignToJob = old })

	var logged []string
	var out, errb syncBuffer
	p := startSpec(t, UserSpec{Argv: []string{"cmd", "/c", "ping -n 30 127.0.0.1 >nul"}, Stdout: &out, Stderr: &errb,
		Logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }})
	if len(logged) != 1 || !strings.Contains(logged[0], "exec as user: job object unavailable (cross-session), using process-tree kill") {
		t.Fatalf("fallback not logged exactly once: %q", logged)
	}
	up := p.(*userProc)
	if !up.treeKillFallback || up.job != 0 {
		t.Fatalf("treeKillFallback = %v, job = %v; want fallback without a job", up.treeKillFallback, up.job)
	}

	// Wait for cmd to start ping, then find it the way Kill does.
	var kids []procEntry
	for deadline := time.Now().Add(5 * time.Second); len(kids) == 0 && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		created, err := creationTime(up.process)
		if err != nil {
			t.Fatal(err)
		}
		procs, err := snapshotProcesses()
		if err != nil {
			t.Fatal(err)
		}
		kids = descendants(procs, uint32(up.pid), created)
	}
	if len(kids) == 0 {
		t.Fatal("cmd never started a child")
	}
	var handles []windows.Handle
	for _, k := range kids {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, k.pid)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		handles = append(handles, h)
	}

	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	if code, _ := p.Wait(); code != 1 {
		t.Fatalf("exit code = %d, want 1 (killed)", code)
	}
	for i, h := range handles {
		if ev, _ := windows.WaitForSingleObject(h, 5000); ev != windows.WAIT_OBJECT_0 {
			t.Fatalf("descendant %d still running after Kill", kids[i].pid)
		}
	}
	if err := p.Kill(); err != nil {
		t.Fatalf("second Kill (everything already gone) = %v, want nil", err)
	}
}
