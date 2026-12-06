package cli

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/winsvc"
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
// winsvc.Run with run. The desktop helper is never really spawned (spawning
// fails unless FakeAgentSpawn installs a fake) and the console session is
// always 1. It returns a restore func.
func FakeSCM(run func(name string, start func(context.Context) (func() error, error), onSession func(uint32, uint32)) error) func() {
	oi, or, osp, oas, osd, ora := isService, runSCM, spawnAgent, agentSession, secureDataDir, refreshAppsEntry
	secureDataDir = func(string) error { return nil }           // tests must not change ACLs
	refreshAppsEntry = func(config.Config) error { return nil } // nor the registry
	isService = func() bool { return true }
	runSCM = run
	spawnAgent = func(string, []string) (int, uint32, error) {
		return 0, 0, errors.New("tests never spawn the desktop helper")
	}
	agentSession = func() (uint32, bool) { return 1, true } // console session 1, whatever the test PC has
	return func() {
		isService, runSCM, spawnAgent, agentSession, secureDataDir, refreshAppsEntry = oi, or, osp, oas, osd, ora
	}
}

// FakeAppsEntryRefresh replaces the service's Installed-apps version refresh
// (call it after FakeSCM). It returns a restore func.
func FakeAppsEntryRefresh(f func(cfg config.Config) error) func() {
	old := refreshAppsEntry
	refreshAppsEntry = f
	return func() { refreshAppsEntry = old }
}

// FakeServiceSystem replaces the service manager and system that
// `rc service install|uninstall|status` act on. It returns a restore func.
func FakeServiceSystem(f func(cfg config.Config, out, errw io.Writer) (winsvc.Manager, winsvc.Env, error)) func() {
	old := serviceSystem
	serviceSystem = f
	return func() { serviceSystem = old }
}

// FakeAgentSpawn replaces session.SpawnAgent in service mode. It returns a
// restore func.
func FakeAgentSpawn(spawn func(exe string, args []string) (int, uint32, error)) func() {
	old := spawnAgent
	spawnAgent = spawn
	return func() { spawnAgent = old }
}

// FakeParentWait replaces winsvc.WaitProcess for the agent's parent watch.
// It returns a restore func.
func FakeParentWait(wait func(ctx context.Context, pid int) error) func() {
	old := waitParent
	waitParent = wait
	return func() { waitParent = old }
}

// FakeAgent makes `rc agent` listen with listen instead of the SYSTEM-only
// pipe and serve d instead of the real desktop. It returns a restore func.
func FakeAgent(listen func(pipe string) (net.Listener, error), d desktop.Desktop) func() {
	ol, od := listenAgent, agentDesktop
	listenAgent = listen
	agentDesktop = func() desktop.Desktop { return d }
	return func() { listenAgent, agentDesktop = ol, od }
}

// FakeSelfExe makes the CLI treat path as its own rc.exe (what `rc update`
// pushes). It returns a restore func.
func FakeSelfExe(path string) func() {
	old := selfExe
	selfExe = func() (string, error) { return path, nil }
	return func() { selfExe = old }
}

// SelfExePath is the rc.exe `rc update` sends (as FakeSelfExe set it).
func SelfExePath() string {
	p, _ := selfExe()
	return p
}

// SetUpdateTiming overrides how often and how long `rc update` polls a
// machine for its new version. It returns a restore func.
func SetUpdateTiming(poll, wait time.Duration) func() {
	op, ow := updatePoll, updateWait
	updatePoll, updateWait = poll, wait
	return func() { updatePoll, updateWait = op, ow }
}

// SetSwapTiming overrides the swap helper's initial delay and how long it
// waits for the new version. It returns a restore func.
func SetSwapTiming(delay, wait time.Duration) func() {
	od, ow := swapDelay, swapWait
	swapDelay, swapWait = delay, wait
	return func() { swapDelay, swapWait = od, ow }
}
