//go:build !windows

package localapi

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"rigcontrol/internal/config"
)

// SocketPath is the control socket used instead of a named pipe.
func SocketPath(cfg config.Config) string { return filepath.Join(cfg.DataDir, "rc.sock") }

// Listen opens the control socket <DataDir>/rc.sock with mode 0600. A stale
// socket file left by a crashed node is replaced; a live one is an error.
func Listen(cfg config.Config) (net.Listener, error) {
	p := SocketPath(cfg)
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(p); err == nil {
		if c, err := net.DialTimeout("unix", p, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("control socket %s is already in use (is another rc node running?)", p)
		}
		if err := os.Remove(p); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", p)
	if err != nil {
		return nil, fmt.Errorf("control socket %s: %w", p, err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Dial returns an HTTP/1.1 client for the local node's control socket. Use
// base URL http://local.
func Dial(cfg config.Config) *http.Client {
	p := SocketPath(cfg)
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", p)
		},
		DisableCompression: true,
	}}
}

// callerName is the node's own account: the 0600 socket admits only that
// account (and root).
func callerName(net.Conn) string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "unknown"
}
