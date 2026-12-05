//go:build windows

package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// consoleGuard turns QuickEdit and Insert mode off for this console's input
// and returns what puts the old mode back. It does nothing when stdin is not
// a console.
func consoleGuard() (restore func()) {
	h := windows.Handle(os.Stdin.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return func() {}
	}
	if err := windows.SetConsoleMode(h, quietConsoleMode(mode)); err != nil {
		return func() {}
	}
	return func() { _ = windows.SetConsoleMode(h, mode) }
}

var procCreateProcessWithTokenW = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateProcessWithTokenW")

// openViewerAsShellUser starts exe with the token of the user's desktop
// (Explorer, which runs un-elevated), so the viewer is not an administrator's
// process although this setup is. The setup holds SeImpersonatePrivilege as an
// elevated administrator, which CreateProcessWithTokenW needs. It fails (the
// caller prints a hint) when there is no desktop shell, e.g. when run as SYSTEM.
func openViewerAsShellUser(exe string, args []string) error {
	shell := windows.GetShellWindow()
	if shell == 0 {
		return errors.New("no desktop is running")
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(shell, &pid); err != nil || pid == 0 {
		return errors.New("could not find the desktop's process")
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("open the desktop process: %w", err)
	}
	defer windows.CloseHandle(proc)
	var tok windows.Token
	if err := windows.OpenProcessToken(proc, windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &tok); err != nil {
		return fmt.Errorf("open the desktop's token: %w", err)
	}
	defer tok.Close()
	// Only the account that ran the setup may use RigControl: if the desktop is another
	// account's (an administrator's password was typed into the prompt), do not start it there.
	shellUser, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("read the desktop's user: %w", err)
	}
	selfUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("read this account: %w", err)
	}
	if err := checkSameUser(selfUser.User.Sid.String(), shellUser.User.Sid.String()); err != nil {
		return err
	}
	var prim windows.Token
	const access = windows.TOKEN_QUERY | windows.TOKEN_ASSIGN_PRIMARY | windows.TOKEN_DUPLICATE | windows.TOKEN_ADJUST_DEFAULT | windows.TOKEN_ADJUST_SESSIONID
	if err := windows.DuplicateTokenEx(tok, access, nil, windows.SecurityImpersonation, windows.TokenPrimary, &prim); err != nil {
		return fmt.Errorf("copy the desktop's token: %w", err)
	}
	defer prim.Close()

	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		return err
	}
	app, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	dir, err := windows.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return err
	}
	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si := windows.StartupInfo{Desktop: desktop}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	// A nil environment: the new process gets the user's own, built from the token.
	r, _, callErr := procCreateProcessWithTokenW.Call(uintptr(prim), 0,
		uintptr(unsafe.Pointer(app)), uintptr(unsafe.Pointer(cmdline)), 0, 0,
		uintptr(unsafe.Pointer(dir)), uintptr(unsafe.Pointer(&si)), uintptr(unsafe.Pointer(&pi)))
	if r == 0 {
		return callErr
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return nil
}
