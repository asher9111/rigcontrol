package cli

import (
	"context"
	"time"
)

// SetDisksTimeout overrides the per-machine disks timeout; it returns a restore func.
func SetDisksTimeout(d time.Duration) func() {
	old := disksTimeout
	disksTimeout = d
	return func() { disksTimeout = old }
}

// SetFollowHook installs f to run after the first record of every followed
// job, with the cancel func of the follow context (simulating Ctrl+C). It
// returns a restore func.
func SetFollowHook(f func(cancel context.CancelFunc)) func() {
	old := followHook
	followHook = f
	return func() { followHook = old }
}
