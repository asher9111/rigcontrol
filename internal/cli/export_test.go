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

// FakeSCM makes `service run` believe it runs under the SCM and replaces
// winsvc.Run with run. It returns a restore func.
func FakeSCM(run func(name string, start func(context.Context) (func() error, error), onSession func(uint32, uint32)) error) func() {
	oi, or := isService, runSCM
	isService = func() bool { return true }
	runSCM = run
	return func() { isService, runSCM = oi, or }
}
