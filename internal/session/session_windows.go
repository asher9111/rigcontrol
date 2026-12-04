//go:build windows

package session

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// noSession is what WTSGetActiveConsoleSessionId returns while no session is
// attached to the console (e.g. during a session switch).
const noSession = 0xFFFFFFFF

// userDesktop is the interactive window station and desktop.
const userDesktop = `winsta0\default`

// Injectable for tests: tests never query real tokens or start processes as
// another user.
var (
	activeConsoleSessionID = windows.WTSGetActiveConsoleSessionId
	queryUserToken         = func(session uint32) (windows.Token, error) {
		var tok windows.Token
		err := windows.WTSQueryUserToken(session, &tok)
		return tok, err
	}
	runningAsSystem = isLocalSystem
)

// isLocalSystem reports whether this process's token user is S-1-5-18.
func isLocalSystem() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	return u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}

// ActiveSession returns the console session ID; false while none is attached.
func ActiveSession() (uint32, bool) {
	id := activeConsoleSessionID()
	return id, id != noSession
}

// userToken returns the primary token of the user logged in at the console.
// The caller closes it.
func userToken() (windows.Token, error) {
	id, ok := ActiveSession()
	if !ok {
		return 0, ErrNoUserSession
	}
	tok, err := queryUserToken(id)
	if errors.Is(err, windows.ERROR_NO_TOKEN) {
		return 0, ErrNoUserSession
	}
	if err != nil {
		return 0, fmt.Errorf("session: user token for session %d: %w", id, err)
	}
	return tok, nil
}

type wts struct{}

// NewWTS returns the Launcher that uses the console session's user token.
// Its methods need the process to run as SYSTEM (ErrNotService otherwise).
func NewWTS() Launcher { return wts{} }

func (wts) PrepareUserCmd(cmd *exec.Cmd) (func(), error) {
	noop := func() {}
	if !runningAsSystem() {
		return noop, ErrNotService
	}
	tok, err := userToken()
	if err != nil {
		return noop, err
	}
	if err := ensureStationAccess(tok); err != nil {
		tok.Close()
		return noop, err
	}
	env, err := tok.Environ(false)
	if err != nil {
		tok.Close()
		return noop, fmt.Errorf("session: user environment: %w", err)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = syscall.Token(tok)
	cmd.Env = mergeEnv(env, cmd.Env)
	var once sync.Once
	return func() { once.Do(func() { tok.Close() }) }, nil
}

func (wts) StartAsUser(argv []string, cwd string) (int, error) {
	if len(argv) == 0 {
		return 0, errors.New("session: empty command")
	}
	if !runningAsSystem() {
		return 0, ErrNotService
	}
	tok, err := userToken()
	if err != nil {
		return 0, err
	}
	defer tok.Close()
	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err != nil {
		return 0, fmt.Errorf("session: user environment: %w", err)
	}
	defer windows.DestroyEnvironmentBlock(env)
	return createAsUser(tok, "", argv, cwd, env,
		windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NEW_CONSOLE)
}

// SpawnAgent starts exe with args as SYSTEM in the active console session,
// on its interactive desktop (the logon screen when nobody is logged in). It
// does not wait for the process.
func SpawnAgent(exe string, args []string) (pid int, sessionID uint32, err error) {
	if !runningAsSystem() {
		return 0, 0, ErrNotService
	}
	id, ok := ActiveSession()
	if !ok {
		return 0, 0, errors.New("session: no session is attached to the console")
	}
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &self); err != nil {
		return 0, 0, fmt.Errorf("session: open own token: %w", err)
	}
	defer self.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil,
		windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, 0, fmt.Errorf("session: duplicate own token: %w", err)
	}
	defer dup.Close()
	// Needs SeTcbPrivilege, which LocalSystem holds.
	if err := windows.SetTokenInformation(dup, windows.TokenSessionId,
		(*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id))); err != nil {
		return 0, 0, fmt.Errorf("session: set token session %d: %w", id, err)
	}
	argv := append([]string{exe}, args...)
	pid, err = createAsUser(dup, exe, argv, "", nil, windows.CREATE_NO_WINDOW)
	if err != nil {
		return 0, 0, err
	}
	return pid, id, nil
}

// createAsUser starts argv with tok on the interactive desktop, closes the
// process and thread handles and returns the PID. app may be empty (argv[0]
// is then searched for); env may be nil (inherit ours).
func createAsUser(tok windows.Token, app string, argv []string, cwd string, env *uint16, flags uint32) (int, error) {
	var appName, dir *uint16
	var err error
	if app != "" {
		if appName, err = windows.UTF16PtrFromString(app); err != nil {
			return 0, err
		}
	}
	if cwd != "" {
		if dir, err = windows.UTF16PtrFromString(cwd); err != nil {
			return 0, err
		}
	}
	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return 0, err
	}
	desktop, err := windows.UTF16PtrFromString(userDesktop)
	if err != nil {
		return 0, err
	}
	si := windows.StartupInfo{Desktop: desktop}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(tok, appName, cmdLine, nil, nil, false, flags, env, dir, &si, &pi); err != nil {
		return 0, fmt.Errorf("session: start %s: %w", argv[0], err)
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return int(pi.ProcessId), nil
}

// mergeEnv returns base with every variable that over also sets replaced by
// over's entry (names compare case-insensitively, as on Windows).
func mergeEnv(base, over []string) []string {
	set := make(map[string]bool, len(over))
	for _, kv := range over {
		k, _ := splitEnv(kv)
		set[strings.ToUpper(k)] = true
	}
	out := make([]string, 0, len(base)+len(over))
	for _, kv := range base {
		if k, _ := splitEnv(kv); !set[strings.ToUpper(k)] {
			out = append(out, kv)
		}
	}
	return append(out, over...)
}

// splitEnv splits "NAME=value". A leading '=' belongs to the name, as in the
// per-drive "=C:=C:\dir" entries.
func splitEnv(kv string) (name, value string) {
	if kv == "" {
		return "", ""
	}
	if i := strings.IndexByte(kv[1:], '=') + 1; i > 0 {
		return kv[:i], kv[i+1:]
	}
	return kv, ""
}
