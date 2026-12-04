// Package session runs programs in the interactive console session. In
// service mode the node is LocalSystem in session 0; this package starts
// processes as the logged-in user and spawns the screen/input helper
// (`rc agent`) into the active console session.
package session

import (
	"errors"
	"io"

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
	// StartUser starts spec as the logged-in user on the interactive desktop,
	// without a window, with output captured.
	StartUser(spec UserSpec) (UserProcess, error)
	// StartAsUser starts argv on the user's desktop in a new console and
	// does not wait for it.
	StartAsUser(argv []string, cwd string) (pid int, err error)
}

// UserSpec describes a process StartUser runs.
type UserSpec struct {
	Argv []string // Argv[0] is resolved on the user's PATH/PATHEXT
	Cwd  string
	Env  []string // extra entries; they override the user's environment
	// Stdout and Stderr receive the output; nil discards it. Stdin is NUL.
	Stdout, Stderr io.Writer
	// Logf, when set, receives diagnostics such as the job-object fallback.
	Logf func(format string, args ...any)
}

// UserProcess is a process started by StartUser.
type UserProcess interface {
	Pid() int
	// Wait waits for the process to exit and for its output to be copied;
	// output still held open by surviving grandchildren is dropped after a
	// short delay.
	Wait() (exitCode int, err error)
	// Kill terminates the process and everything it started.
	Kill() error
	// Close releases the handles; survivors keep running. Call it after
	// Wait. It is safe to call more than once.
	Close()
}
