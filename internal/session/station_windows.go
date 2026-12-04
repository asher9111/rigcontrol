//go:build windows

package session

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Why this exists: os/exec cannot set STARTUPINFO.lpDesktop, so a process
// started with a user token (PrepareUserCmd) inherits the service's
// non-interactive window station (Service-0x0-3e7$\Default). The user token
// has no access to it, and anything that loads user32 (cmd.exe, PowerShell,
// most CLIs) dies at init with STATUS_DLL_INIT_FAILED (0xC0000142). As in
// Microsoft's "Starting an Interactive Client Process" sample, we add allow
// ACEs for the token's logon SID to our window station and its Default
// desktop before starting the child.

var (
	modUser32 = windows.NewLazySystemDLL("user32.dll")

	procGetProcessWindowStation  = modUser32.NewProc("GetProcessWindowStation")
	procGetUserObjectInformation = modUser32.NewProc("GetUserObjectInformationW")
	procOpenWindowStation        = modUser32.NewProc("OpenWindowStationW")
	procCloseWindowStation       = modUser32.NewProc("CloseWindowStation")
	procOpenDesktop              = modUser32.NewProc("OpenDesktopW")
	procCloseDesktop             = modUser32.NewProc("CloseDesktop")
)

const (
	uoiName = 2 // UOI_NAME

	winstaAllAccess = 0x37F // WINSTA_ALL_ACCESS
	winstaAccess    = winstaAllAccess | windows.READ_CONTROL

	// DESKTOP_READOBJECTS | CREATEWINDOW | CREATEMENU | HOOKCONTROL |
	// JOURNALRECORD | JOURNALPLAYBACK | ENUMERATE | WRITEOBJECTS | SWITCHDESKTOP
	desktopAccess = 0x1FF | windows.READ_CONTROL
)

// Injectable for tests: tests never change a real window station ACL.
var grantStationAccess = grantWindowStation

// grantedSIDs caches the logon SIDs already granted (one per logon session).
var grantedSIDs sync.Map

// ensureStationAccess grants tok's logon SID access to our window station
// and desktop, once per SID. Failures are not cached.
func ensureStationAccess(tok windows.Token) error {
	sid, err := logonSID(tok)
	if err != nil {
		return err
	}
	key := sid.String()
	if _, ok := grantedSIDs.Load(key); ok {
		return nil
	}
	if err := grantStationAccess(sid); err != nil {
		return fmt.Errorf("session: grant window station access to %s: %w", key, err)
	}
	grantedSIDs.Store(key, struct{}{})
	return nil
}

// logonSID returns a copy of tok's logon SID (the group with
// SE_GROUP_LOGON_ID), or its user SID if it has none.
func logonSID(tok windows.Token) (*windows.SID, error) {
	groups, err := tok.GetTokenGroups()
	if err != nil {
		return nil, fmt.Errorf("session: token groups: %w", err)
	}
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_LOGON_ID == windows.SE_GROUP_LOGON_ID {
			return g.Sid.Copy()
		}
	}
	u, err := tok.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("session: token user: %w", err)
	}
	return u.User.Sid.Copy()
}

// grantWindowStation adds allow ACEs for sid to this process's window
// station and to its Default desktop.
func grantWindowStation(sid *windows.SID) error {
	cur, _, err := procGetProcessWindowStation.Call()
	if cur == 0 {
		return fmt.Errorf("GetProcessWindowStation: %w", err)
	}
	name, err := userObjectName(windows.Handle(cur))
	if err != nil {
		return err
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	ws, _, err := procOpenWindowStation.Call(uintptr(unsafe.Pointer(namePtr)), 0,
		windows.READ_CONTROL|windows.WRITE_DAC)
	if ws == 0 {
		return fmt.Errorf("OpenWindowStation %s: %w", name, err)
	}
	defer procCloseWindowStation.Call(ws)
	if err := grantObject(windows.Handle(ws), sid, winstaAccess); err != nil {
		return fmt.Errorf("window station %s: %w", name, err)
	}

	deskName, _ := windows.UTF16PtrFromString("Default")
	// OpenDesktop opens the desktop on the calling process's window station.
	d, _, err := procOpenDesktop.Call(uintptr(unsafe.Pointer(deskName)), 0, 0,
		windows.READ_CONTROL|windows.WRITE_DAC)
	if d == 0 {
		return fmt.Errorf("OpenDesktop %s\\Default: %w", name, err)
	}
	defer procCloseDesktop.Call(d)
	if err := grantObject(windows.Handle(d), sid, desktopAccess); err != nil {
		return fmt.Errorf("desktop %s\\Default: %w", name, err)
	}
	return nil
}

// userObjectName returns the name of a window station or desktop.
func userObjectName(h windows.Handle) (string, error) {
	buf := make([]uint16, 256)
	var need uint32
	r, _, err := procGetUserObjectInformation.Call(uintptr(h), uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need)))
	if r == 0 {
		return "", fmt.Errorf("GetUserObjectInformation: %w", err)
	}
	return windows.UTF16ToString(buf), nil
}

// grantObject adds an allow ACE with mask for sid to the DACL of a window
// station or desktop, unless one already covers it.
func grantObject(h windows.Handle, sid *windows.SID, mask windows.ACCESS_MASK) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("GetSecurityInfo: %w", err)
	}
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || (err == nil && dacl == nil) {
		return nil // no DACL or a NULL DACL: everyone has access
	}
	if err != nil {
		return fmt.Errorf("DACL: %w", err)
	}
	if hasAllowACE(dacl, sid, mask) {
		return nil
	}
	var pin runtime.Pinner
	pin.Pin(sid)
	defer pin.Unpin()
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: mask,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, dacl)
	if err != nil {
		return fmt.Errorf("SetEntriesInAcl: %w", err)
	}
	if err := windows.SetSecurityInfo(h, windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		return fmt.Errorf("SetSecurityInfo: %w", err)
	}
	return nil
}

// hasAllowACE reports whether dacl has an allow ACE for sid covering mask.
func hasAllowACE(dacl *windows.ACL, sid *windows.SID, mask windows.ACCESS_MASK) bool {
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if windows.EqualSid((*windows.SID)(unsafe.Pointer(&ace.SidStart)), sid) && ace.Mask&mask == mask {
			return true
		}
	}
	return false
}
