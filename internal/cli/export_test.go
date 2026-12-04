package cli

import "time"

// SetDisksTimeout overrides the per-machine disks timeout; it returns a restore func.
func SetDisksTimeout(d time.Duration) func() {
	old := disksTimeout
	disksTimeout = d
	return func() { disksTimeout = old }
}
