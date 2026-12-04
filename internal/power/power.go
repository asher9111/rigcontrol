// Package power reboots, shuts down and logs off the machine.
package power

import (
	"time"

	"rigcontrol/internal/session"
)

var (
	// ErrUnsupported is returned on platforms without a backend.
	ErrUnsupported = session.ErrUnsupported
	// ErrNoUserSession is returned by Logoff when nobody is logged in.
	ErrNoUserSession = session.ErrNoUserSession
)

// Delay is how long the machine waits between accepting a power request and
// acting on it, so the reply and the audit entry get out first and a local
// user sees a countdown.
const Delay = 10 * time.Second

// Power changes the machine's power state.
type Power interface {
	// Reboot restarts the machine after delay; the OS shows the countdown.
	Reboot(delay time.Duration, reason string) error
	// Shutdown powers the machine off after delay.
	Shutdown(delay time.Duration, reason string) error
	// Logoff signs the console user out at once (ErrNoUserSession if none).
	Logoff() error
}
