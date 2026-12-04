package power

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/session"
)

const (
	shtdnReasonMajorOther = 0x00000000
	shtdnReasonFlagPlan   = 0x80000000
)

var (
	advapi32               = windows.NewLazySystemDLL("advapi32.dll")
	procInitiateShutdownEx = advapi32.NewProc("InitiateSystemShutdownExW")
	wtsapi32               = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSLogoffSession   = wtsapi32.NewProc("WTSLogoffSession")
)

type realPower struct{}

// New returns the Windows implementation.
func New() Power { return realPower{} }

func (realPower) Reboot(d time.Duration, reason string) error   { return initiate(d, reason, true) }
func (realPower) Shutdown(d time.Duration, reason string) error { return initiate(d, reason, false) }

// enableShutdownPrivilege turns on SeShutdownPrivilege in the process token.
func enableShutdownPrivilege() error {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); err != nil {
		return fmt.Errorf("power: open token: %w", err)
	}
	defer tok.Close()
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeShutdownPrivilege"), &luid); err != nil {
		return fmt.Errorf("power: look up privilege: %w", err)
	}
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	if err := windows.AdjustTokenPrivileges(tok, false, &tp, uint32(unsafe.Sizeof(tp)), nil, nil); err != nil {
		return fmt.Errorf("power: enable SeShutdownPrivilege: %w", err)
	}
	return nil
}

func initiate(d time.Duration, reason string, reboot bool) error {
	if err := enableShutdownPrivilege(); err != nil {
		return err
	}
	msg, err := windows.UTF16PtrFromString(reason)
	if err != nil {
		return err
	}
	var rb uintptr
	if reboot {
		rb = 1
	}
	secs := uintptr(d / time.Second)
	// force=false: programs may still ask the user to save their work.
	r, _, e := procInitiateShutdownEx.Call(0, uintptr(unsafe.Pointer(msg)), secs, 0, rb,
		uintptr(shtdnReasonFlagPlan|shtdnReasonMajorOther))
	if r == 0 {
		return fmt.Errorf("power: InitiateSystemShutdownEx: %w", e)
	}
	return nil
}

func (realPower) Logoff() error {
	id, ok := session.ActiveSession()
	if !ok || !session.UserLoggedIn() {
		return ErrNoUserSession
	}
	// WTS_CURRENT_SERVER_HANDLE is NULL.
	r, _, e := procWTSLogoffSession.Call(0, uintptr(id), 0)
	if r == 0 {
		return fmt.Errorf("power: WTSLogoffSession: %w", e)
	}
	return nil
}
