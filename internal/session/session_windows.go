//go:build windows

package session

import (
	"errors"
	"fmt"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// noSession is what WTSGetActiveConsoleSessionId returns while no session is
// attached to the console (e.g. during a session switch).
const noSession = 0xFFFFFFFF

// userDesktop is the interactive window station and desktop. Processes we
// start with a user token must land there: the service's own window station
// lives in session 0 and is inaccessible to them (user32 init would fail
// with STATUS_DLL_INIT_FAILED).
const userDesktop = `winsta0\default`

// Injectable for tests: tests never query real tokens or call
// CreateProcessAsUser.
var (
	activeConsoleSessionID = windows.WTSGetActiveConsoleSessionId
	queryUserToken         = func(session uint32) (windows.Token, error) {
		var tok windows.Token
		err := windows.WTSQueryUserToken(session, &tok)
		return tok, err
	}
	runningAsSystem     = isLocalSystem
	createProcessAsUser = windows.CreateProcessAsUser
)

var errEmptyCommand = errors.New("session: empty command")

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

// UserLoggedIn reports whether a user is actually logged in at the console.
// A console session exists even at the logon screen, so this asks for the
// session's user token (ERROR_NO_TOKEN means nobody). When the question can't
// be answered (not running as SYSTEM), it falls back to "a console session
// exists".
func UserLoggedIn() bool {
	tok, err := userToken()
	switch {
	case err == nil:
		tok.Close()
		return true
	case errors.Is(err, ErrNoUserSession):
		return false
	}
	_, ok := ActiveSession()
	return ok
}

// userLaunch gets the user token and the user's environment (merged with
// extra) and resolves argv[0] on the user's PATH. The caller closes tok.
func userLaunch(argv []string, cwd string, extra []string) (tok windows.Token, app string, env []string, err error) {
	if len(argv) == 0 {
		return 0, "", nil, errEmptyCommand
	}
	if !runningAsSystem() {
		return 0, "", nil, ErrNotService
	}
	if tok, err = userToken(); err != nil {
		return 0, "", nil, err
	}
	userEnv, err := tok.Environ(false)
	if err != nil {
		tok.Close()
		return 0, "", nil, fmt.Errorf("session: user environment: %w", err)
	}
	env = mergeEnv(userEnv, extra)
	if app, err = resolveOnUserPath(argv[0], cwd, env); err != nil {
		tok.Close()
		return 0, "", nil, fmt.Errorf("session: %w", err)
	}
	return tok, app, env, nil
}

type wts struct{}

// NewWTS returns the Launcher that uses the console session's user token.
// Its methods need the process to run as SYSTEM (ErrNotService otherwise).
func NewWTS() Launcher { return wts{} }

func (wts) StartAsUser(argv []string, cwd string) (int, error) {
	tok, app, env, err := userLaunch(argv, cwd, nil)
	if err != nil {
		return 0, err
	}
	defer tok.Close()
	pi, err := createAsUser(tok, launch{app: app, argv: argv, cwd: cwd, env: env, flags: windows.CREATE_NEW_CONSOLE})
	if err != nil {
		return 0, err
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return int(pi.ProcessId), nil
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
	pi, err := createAsUser(dup, launch{app: exe, argv: argv, flags: windows.CREATE_NO_WINDOW})
	if err != nil {
		return 0, 0, err
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return int(pi.ProcessId), id, nil
}

// launch describes one CreateProcessAsUser call.
type launch struct {
	app   string // resolved program path
	argv  []string
	cwd   string             // "" = ours
	env   []string           // nil = inherit ours
	flags uint32             // creation flags
	std   *[3]windows.Handle // stdin, stdout, stderr (inheritable); nil = none
}

// createAsUser starts l with tok on the interactive desktop and returns the
// process information; the caller closes pi.Process and pi.Thread. With std
// handles set, only those handles are inherited (PROC_THREAD_ATTRIBUTE_HANDLE_LIST).
func createAsUser(tok windows.Token, l launch) (windows.ProcessInformation, error) {
	var pi windows.ProcessInformation
	appName, err := windows.UTF16PtrFromString(l.app)
	if err != nil {
		return pi, err
	}
	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(l.argv))
	if err != nil {
		return pi, err
	}
	var dir *uint16
	if l.cwd != "" {
		if dir, err = windows.UTF16PtrFromString(l.cwd); err != nil {
			return pi, err
		}
	}
	desktop, err := windows.UTF16PtrFromString(userDesktop)
	if err != nil {
		return pi, err
	}
	flags := l.flags
	var envBlock *uint16
	if l.env != nil {
		if envBlock, err = makeEnvBlock(l.env); err != nil {
			return pi, err
		}
		flags |= windows.CREATE_UNICODE_ENVIRONMENT
	}

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(windows.StartupInfo{}))
	si.Desktop = desktop
	inherit := false
	if l.std != nil {
		al, err := windows.NewProcThreadAttributeList(1)
		if err != nil {
			return pi, fmt.Errorf("session: attribute list: %w", err)
		}
		defer al.Delete()
		handles := l.std[:]
		if err := al.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
			unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
			return pi, fmt.Errorf("session: handle list: %w", err)
		}
		si.Cb = uint32(unsafe.Sizeof(si))
		si.ProcThreadAttributeList = al.List()
		si.Flags = windows.STARTF_USESTDHANDLES
		si.StdInput, si.StdOutput, si.StdErr = l.std[0], l.std[1], l.std[2]
		flags |= windows.EXTENDED_STARTUPINFO_PRESENT
		inherit = true
	}
	if err := createProcessAsUser(tok, appName, cmdLine, nil, nil, inherit, flags, envBlock, dir, &si.StartupInfo, &pi); err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("session: start %s: %w", l.app, err)
	}
	return pi, nil
}

// makeEnvBlock builds a CREATE_UNICODE_ENVIRONMENT block: NUL-terminated
// "NAME=value" strings, sorted by name as CreateProcess requires, followed
// by an empty string.
func makeEnvBlock(env []string) (*uint16, error) {
	var b []uint16
	for _, kv := range sortEnv(env) {
		for i := 0; i < len(kv); i++ {
			if kv[i] == 0 {
				return nil, fmt.Errorf("session: environment entry %q contains NUL", kv)
			}
		}
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	if len(b) == 0 {
		b = append(b, 0) // an empty block still needs its terminator pair
	}
	b = append(b, 0)
	return &b[0], nil
}
