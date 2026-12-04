// Package session runs programs in the interactive console session. In
// service mode the node is LocalSystem in session 0; this package starts
// processes as the logged-in user and spawns the screen/input helper
// (`rc agent`) into the active console session.
package session

import (
	"errors"
	"os/exec"

	"rigcontrol/internal/desktop"
)

var (
	// ErrNoUserSession is returned when nobody is logged in at the console.
	ErrNoUserSession = errors.New("nobody is logged in")
	// ErrNotService is returned when the process is not running as SYSTEM.
	ErrNotService = errors.New("this needs the RigControl service (running as SYSTEM)")
	// ErrUnsupported is returned on platforms without a backend.
	ErrUnsupported = desktop.ErrUnsupported
)

// Launcher runs programs as the user logged in at the console.
type Launcher interface {
	// PrepareUserCmd makes cmd run as the logged-in user with the user's
	// environment (cmd.Env entries the caller already set win). Other
	// SysProcAttr fields are kept. cleanup is never nil and must be called
	// after cmd.Wait (or if cmd is never started); it is safe to call twice.
	PrepareUserCmd(cmd *exec.Cmd) (cleanup func(), err error)
	// StartAsUser starts argv on the user's desktop in a new console and
	// does not wait for it.
	StartAsUser(argv []string, cwd string) (pid int, err error)
}
