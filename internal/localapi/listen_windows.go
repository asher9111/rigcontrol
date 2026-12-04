//go:build windows

package localapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"rigcontrol/internal/config"
)

// pipeSDDL grants SYSTEM and Administrators full access; allowed users are
// appended. "P" blocks inherited entries.
const pipeSDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)"

// Listen opens the control pipe cfg.Pipe. Access is limited to SYSTEM,
// Administrators and cfg.AllowedSIDs (the current user when none are set).
// It fails if another process already owns the pipe.
func Listen(cfg config.Config) (net.Listener, error) {
	sids := cfg.AllowedSIDs
	if len(sids) == 0 {
		sid, err := currentUserSID()
		if err != nil {
			return nil, fmt.Errorf("control pipe: current user: %w", err)
		}
		sids = []string{sid}
	}
	sd := pipeSDDL
	for _, s := range sids {
		if _, err := windows.StringToSid(s); err != nil {
			return nil, fmt.Errorf("control pipe: invalid allowed SID %q: %w", s, err)
		}
		sd += "(A;;GA;;;" + s + ")"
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
func Dial(cfg config.Config) *http.Client {
	pipe := cfg.Pipe
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return winio.DialPipeContext(ctx, pipe)
		},
		DisableCompression: true,
	}}
}

func currentUserSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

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
	if name, _, _, err := u.User.Sid.LookupAccount(""); err == nil && name != "" {
		return name
	}
	return u.User.Sid.String()
}
