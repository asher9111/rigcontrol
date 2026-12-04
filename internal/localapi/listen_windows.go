//go:build windows

package localapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"rigcontrol/internal/config"
)

// pipeSDDL grants SYSTEM and Administrators full access; allowed users are
// appended. "P" blocks inherited entries.
const pipeSDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)"

// pipeClientMask is FILE_GENERIC_READ|FILE_GENERIC_WRITE without
// FILE_APPEND_DATA (0x4), which on a pipe is FILE_CREATE_PIPE_INSTANCE. All
// instances of a pipe name share the first creator's security descriptor, so a
// client allowed to create an instance could run its own server on the name
// with an owner that passes Dial's check.
const pipeClientMask = "0x12019b"

// buildPipeSDDL returns the pipe's SDDL: SYSTEM and Administrators full, the
// process's own account (self) full (it creates the pipe's later instances in
// console mode), every other allowed SID connect-only.
func buildPipeSDDL(sids []string, self string) (string, error) {
	sd := pipeSDDL
	for _, s := range sids {
		sid, err := windows.StringToSid(s)
		if err != nil {
			return "", fmt.Errorf("invalid allowed SID %q: %w", s, err)
		}
		if sid.String() != self {
			sd += "(A;;" + pipeClientMask + ";;;" + s + ")"
		}
	}
	// Always the running account, even if allowed_sids omits it.
	return sd + "(A;;GA;;;" + self + ")", nil
}

// Listen opens the control pipe cfg.Pipe. Access is limited to SYSTEM,
// Administrators and cfg.AllowedSIDs (the current user when none are set).
// It fails if another process already owns the pipe.
func Listen(cfg config.Config) (net.Listener, error) {
	self, err := currentUserSID()
	if err != nil {
		return nil, fmt.Errorf("control pipe: current user: %w", err)
	}
	sids := cfg.AllowedSIDs
	if len(sids) == 0 {
		sids = []string{self}
	}
	sd, err := buildPipeSDDL(sids, self)
	if err != nil {
		return nil, fmt.Errorf("control pipe: %w", err)
	}
	ln, err := winio.ListenPipe(cfg.Pipe, &winio.PipeConfig{SecurityDescriptor: sd})
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, fmt.Errorf("control pipe %s is already in use (is another rc node running?)", cfg.Pipe)
		}
		return nil, fmt.Errorf("control pipe %s: %w", cfg.Pipe, err)
	}
	return ln, nil
}

// Dial returns an HTTP/1.1 client for the local node's control pipe. Use base
// URL http://local.
//
// The pipe name is a well-known one that any local user could create first,
// and what goes through it (typed text, files, commands) is sensitive. So
// after connecting, Dial checks who owns the pipe object and returns
// ErrUntrustedServer unless it is SYSTEM, Administrators or the CLI's own
// user. The owner is read from the client handle with GetSecurityInfo
// (GENERIC_READ includes READ_CONTROL). The obvious alternative, opening the
// server process's token, is not possible: a non-elevated CLI cannot
// OpenProcessToken a SYSTEM or elevated process. A pipe's owner defaults to
// the creating token's default owner, which is SYSTEM or Administrators for
// the service and for elevated admins; a non-admin squatter cannot set
// either as owner.
func Dial(cfg config.Config) *http.Client {
	pipe := cfg.Pipe
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialVerified(ctx, pipe, pipeOwner)
		},
		DisableCompression: true,
	}}
}

const (
	sidSystem         = "S-1-5-18"
	sidAdministrators = "S-1-5-32-544"
)

// dialVerified connects to pipe and closes the connection unless owner
// reports a trusted owner for it.
func dialVerified(ctx context.Context, pipe string, owner func(windows.Handle) (string, error)) (net.Conn, error) {
	self, err := currentUserSID()
	if err != nil {
		return nil, fmt.Errorf("control pipe: current user: %w", err)
	}
	c, err := winio.DialPipeContext(ctx, pipe)
	if err != nil {
		return nil, err
	}
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		c.Close()
		return nil, ErrUntrustedServer
	}
	sid, err := owner(windows.Handle(f.Fd()))
	if err != nil || (sid != sidSystem && sid != sidAdministrators && sid != self) {
		c.Close()
		return nil, ErrUntrustedServer
	}
	return c, nil
}

// pipeOwner returns the owner SID of the pipe object behind h.
func pipeOwner(h windows.Handle) (string, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	o, _, err := sd.Owner()
	if err != nil || o == nil {
		return "", fmt.Errorf("pipe has no owner: %v", err)
	}
	return o.String(), nil
}

var userSID = sync.OnceValues(func() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
})

func currentUserSID() (string, error) { return userSID() }

// callerName returns the account of the process on the other end of a pipe
// connection, from that process's token (the kernel reports the client PID).
func callerName(c net.Conn) string {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return "unknown"
	}
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(windows.Handle(f.Fd()), &pid); err != nil {
		return "unknown"
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "unknown"
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return "unknown"
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return "unknown"
	}
	return accountName(u.User.Sid)
}

// lookupAccount resolves a SID to its account name; a seam for tests.
var lookupAccount = func(sid *windows.SID) string {
	if name, _, _, err := sid.LookupAccount(""); err == nil && name != "" {
		return name
	}
	return sid.String()
}

// names caches account names by SID string: LookupAccount can be a slow
// round trip to a domain controller, and connections are frequent.
var names sync.Map

func accountName(sid *windows.SID) string {
	key := sid.String()
	if v, ok := names.Load(key); ok {
		return v.(string)
	}
	name := lookupAccount(sid)
	names.Store(key, name)
	return name
}
