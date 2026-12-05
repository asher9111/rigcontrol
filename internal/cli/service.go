package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/acl"
	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/firewall"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/sas"
	"rigcontrol/internal/service"
	"rigcontrol/internal/session"
	"rigcontrol/internal/update"
	"rigcontrol/internal/winsvc"
)

// serviceName is the SCM name of the Windows service.
const serviceName = winsvc.ServiceName

// Seams for tests: nothing in tests talks to the SCM, spawns the desktop
// helper, creates its SYSTEM-only pipe or touches the real desktop.
var (
	isService     = winsvc.IsService
	runSCM        = winsvc.Run
	spawnAgent    = session.SpawnAgent
	agentSession  = session.ActiveSession
	waitParent    = winsvc.WaitProcess
	listenAgent   = winsvc.ListenAgentPipe
	agentDesktop  = func() desktop.Desktop { return desktop.NewLocal() }
	secureDataDir = acl.SecureDataDir
	// refreshAppsEntry brings the version in Windows' Installed apps up to
	// date (after `rc update`); it writes the registry.
	refreshAppsEntry = func(cfg config.Config) error {
		_, e, err := serviceSystem(cfg, io.Discard, io.Discard)
		if err != nil {
			return err
		}
		return winsvc.RefreshAppsEntryVersion(e)
	}
)

func init() {
	Register(newServiceCmd)
	Register(newAgentCmd)
}

func newServiceCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Install, run and check the RigControl node",
		Args:  UsageArgs(cobra.NoArgs),
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	var noFirewall bool
	run := &cobra.Command{
		Use:   "run",
		Short: "Run the node in the foreground (Ctrl+C stops it)",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if isService() {
				return runAsService(opts, !noFirewall)
			}
			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runService(ctx, cmd, opts, cfg, !noFirewall)
		},
	}
	run.Flags().BoolVar(&noFirewall, "no-firewall", false, "do not add Windows Firewall rules")
	cmd.AddCommand(run, newServiceInstallCmd(opts), newServiceUninstallCmd(opts), newServiceStatusCmd(opts), newServiceSwapCmd(opts))
	return cmd
}

// Seams for tests of the swap helper.
var (
	swapDelay = time.Second       // lets the node send its 202 before it is stopped
	swapWait  = update.HealthWait // for the new version to answer
)

// newServiceSwapCmd is the hidden update helper the service starts from a
// staged rc.new.exe (POST /v1/update): `rc service swap --service <name>
// --dir <install dir> --expect-version <v> --expect-sha <hex>`. It runs as
// SYSTEM, detached from the service it restarts, and logs to update.log in
// the data folder (never service.log, which the service holds).
func newServiceSwapCmd(opts *Options) *cobra.Command {
	var name, dir, version, sha string
	cmd := &cobra.Command{
		Use:    "swap",
		Short:  "Swap in a pushed rc.exe and restart the service (started by the service)",
		Hidden: true,
		Args:   UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name == "" || dir == "" || sha == "" {
				return usageFail("--service, --dir and --expect-sha are required")
			}
			return runSwap(opts, name, dir, version, sha)
		},
	}
	f := cmd.Flags()
	f.StringVar(&name, "service", serviceName, "service to restart")
	f.StringVar(&dir, "dir", "", "install folder holding rc.exe and the staged rc.new.exe")
	f.StringVar(&version, "expect-version", "", "version of the staged exe (for the log)")
	f.StringVar(&sha, "expect-sha", "", "SHA-256 the node must report once it runs the staged exe")
	return cmd
}

// runSwap swaps the staged exe in (update.Swap), appending its progress and
// result to update.log in the data folder.
func runSwap(opts *Options, name, dir, version, sha string) error {
	dataDir := opts.DataDir
	if dataDir == "" {
		dataDir = config.Default().DataDir
	}
	f, err := os.OpenFile(filepath.Join(dataDir, "update.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		update.Discard(dir)
		return err
	}
	defer f.Close()
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags)
	defer func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) }()

	if err := swap(opts, name, dir, version, sha); err != nil {
		log.Printf("update: version %s FAILED: %v", version, err)
		return err
	}
	log.Printf("update: version %s (sha256 %s) is running", version, sha)
	return nil
}

func swap(opts *Options, name, dir, version, sha string) error {
	log.Printf("update: swapping in version %s (sha256 %s) in %s, service %s", version, sha, dir, name)
	// Failing before update.Swap: drop the staged exe so it does not block
	// the next update (Swap itself cleans up after its own failures).
	early := func(err error) error {
		update.Discard(dir)
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	release, err := update.HoldLock(dir)
	if err != nil {
		return early(fmt.Errorf("mark the update as in progress: %w", err))
	}
	defer release()
	cfg, err := loadConfig(opts)
	if err != nil {
		return early(err)
	}
	m, _, err := serviceSystem(cfg, io.Discard, io.Discard)
	if err != nil {
		return early(err)
	}
	time.Sleep(swapDelay)
	return update.Swap(&swapController{m: m, name: name, cfg: cfg}, update.OSFS{}, dir, sha, swapWait)
}

// swapController is the service the swap helper restarts; its health is the
// running exe's SHA-256 from /local/self on the control pipe.
type swapController struct {
	m    winsvc.Manager
	name string
	cfg  config.Config
}

func (c *swapController) Stop(timeout time.Duration) error { return c.m.Stop(c.name, timeout) }

// Start starts the stopped service. It refuses with update.ErrAlreadyRunning
// when the service is not stopped (the SCM's restart-on-failure may have
// started it), which the Manager's own Start would accept silently.
func (c *swapController) Start() error {
	if st, err := c.m.State(c.name); err == nil && st != "stopped" {
		return fmt.Errorf("%w (%s)", update.ErrAlreadyRunning, st)
	}
	return c.m.Start(c.name)
}

func (c *swapController) Healthy(ctx context.Context) (string, bool) {
	hc := localapi.Dial(c.cfg)
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local/local/self", nil)
	if err != nil {
		return "", false
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var self struct {
		ExeSHA256 string `json:"exe_sha256"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&self) != nil {
		return "", false
	}
	return self.ExeSHA256, true
}

// newAgentCmd is the hidden desktop helper the service spawns into the
// console session: `rc agent --pipe <name> --parent <pid>`.
func newAgentCmd(_ *Options) *cobra.Command {
	var pipe string
	var parent int
	cmd := &cobra.Command{
		Use:    "agent",
		Short:  "Desktop helper started by the RigControl service",
		Hidden: true,
		Args:   UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if pipe == "" {
				return UsageError(errors.New("--pipe is required"))
			}
			return runAgent(cmd.Context(), pipe, parent)
		},
	}
	// Shadows the global --pipe (the node's control pipe).
	cmd.Flags().StringVar(&pipe, "pipe", "", "pipe to serve the desktop on (SYSTEM only)")
	cmd.Flags().IntVar(&parent, "parent", 0, "exit when this process (the service) exits")
	return cmd
}

// runAgent serves the console desktop on pipe until ctx is done or the
// parent process (the service) exits or cannot be watched. It has no idle
// exit: it stays up as long as the service runs, so desktop calls never hit
// a restart gap.
func runAgent(ctx context.Context, pipe string, parent int) error {
	ln, err := listenAgent(pipe)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if parent > 0 {
		go func() {
			// Fails closed: if the parent cannot be watched, the agent
			// exits rather than outlive the service.
			_ = waitParent(ctx, parent)
			cancel()
		}()
	}
	return desktop.ServeAgent(ctx, ln, agentDesktop(), desktop.AgentOptions{})
}

// readConfig and warnOut are seams for tests.
var (
	readConfig           = config.Load
	warnOut    io.Writer = os.Stderr
)

// warnConfigUnreadable prints the config_unreadable warning in the same
// shapes as warn (loadConfig has no command to hang it on).
func warnConfigUnreadable(opts *Options, msg string) {
	if opts.JSON {
		_ = json.NewEncoder(warnOut).Encode(map[string]errorBody{"warning": {Code: "config_unreadable", Message: msg}})
		return
	}
	fmt.Fprintln(warnOut, "warning: "+msg)
}

// loadConfig reads config.json from --data-dir (default: RC_DATA_DIR or the
// built-in data directory) and applies --pipe.
func loadConfig(opts *Options) (config.Config, error) {
	cfg, unreadable, err := config.ResolveWith(readConfig, opts.DataDir, opts.Pipe)
	if err != nil {
		return cfg, err
	}
	if unreadable {
		warnConfigUnreadable(opts, "config.json is not readable by this account; using defaults")
	}
	return cfg, nil
}

func runService(ctx context.Context, cmd *cobra.Command, opts *Options, cfg config.Config, withFirewall bool) error {
	var so []service.Option
	if withFirewall {
		so = append(so, firewallCheck(cfg))
	}
	svc, err := service.Start(ctx, cfg, so...)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if withFirewall {
		note := out
		if opts.JSON {
			note = cmd.ErrOrStderr() // keep stdout pure JSON
		}
		firewall.Ensure(cfg.Port, cfg.DiscoveryPort, note, cmd.ErrOrStderr())
	}
	if opts.JSON {
		_ = json.NewEncoder(out).Encode(map[string]any{
			"event": "started", "name": svc.Name(), "addr": svc.Addr(),
			"pipe": cfg.Pipe, "fingerprint": svc.Trust().Fingerprint(),
		})
	} else {
		fmt.Fprintf(out, "rc node %s (fingerprint %s)\npeer API on %s, control pipe %s\nCtrl+C to stop\n",
			svc.Name(), svc.Trust().Fingerprint(), svc.Addr(), cfg.Pipe)
	}
	<-ctx.Done()
	err = svc.Stop()
	if opts.JSON {
		_ = json.NewEncoder(out).Encode(map[string]any{"event": "stopped"})
	} else {
		fmt.Fprintln(out, "stopped")
	}
	return err
}

// serviceOptions is what service mode adds to service.Start: programs run as
// the logged-in user, and the desktop is the session agent's (a session-0
// service cannot see the user's screen itself).
func serviceOptions(sup *winsvc.Supervisor) []service.Option {
	agent := desktop.NewAgentClient(sup.Dial)
	return []service.Option{
		service.WithLauncher(session.NewWTS()),
		service.WithDesktop(agent),
		service.WithLive(agent),
		service.WithSAS(sas.Send),
	}
}

// firewallCheck lets /local/self report whether cfg's firewall rules exist
// (read-only: netsh show rule).
func firewallCheck(cfg config.Config) service.Option {
	return service.WithFirewallCheck(func() bool { return firewall.Present(cfg.Port, cfg.DiscoveryPort) })
}

// runAsService runs the node under the SCM. Stderr goes nowhere in service
// mode, so everything is written to <DataDir>\service.log.
func runAsService(opts *Options, withFirewall bool) error {
	dir := opts.DataDir
	if dir == "" {
		dir = config.Default().DataDir
	}
	// Lock the folder down before the log is created or rotated in it. This
	// is idempotent and keeps the keys private even if the folder was made or
	// loosened by something else. A failure must not stop the node; it is
	// logged once the log is open.
	lockErr := os.MkdirAll(dir, 0o700)
	if lockErr == nil {
		lockErr = secureDataDir(dir)
	}
	lw, err := openServiceLog(dir, serviceLogMax, serviceLogKeep)
	if err != nil {
		return err
	}
	defer lw.Close()
	log.SetOutput(lw)
	log.SetFlags(log.LstdFlags)
	if lockErr != nil {
		log.Printf("rc: warning: could not lock down %s: %v", dir, lockErr)
	}

	err = serveUnderSCM(opts, withFirewall, lw)
	if err != nil {
		log.Printf("rc: service: %v", err)
	}
	return err
}

func serveUnderSCM(opts *Options, withFirewall bool, lw io.Writer) error {
	cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The supervisor keeps `rc agent` running in the console session; the
	// SCM's session events move it along.
	// Hash this exe now rather than on the first update or health check.
	go update.OwnSHA()
	sup := winsvc.NewSupervisor(spawnAgent, exe)
	sup.ActiveSession = agentSession
	start := func(ctx context.Context) (func() error, error) {
		sup.Start(ctx)
		so := serviceOptions(sup)
		if withFirewall {
			so = append(so, firewallCheck(cfg))
		}
		svc, err := service.Start(ctx, cfg, so...)
		if err != nil {
			sup.Stop()
			return nil, err
		}
		if withFirewall {
			firewall.Ensure(cfg.Port, cfg.DiscoveryPort, lw, lw)
		}
		log.Printf("rc: node %s (fingerprint %s) started; peer API on %s, control pipe %s",
			svc.Name(), svc.Trust().Fingerprint(), svc.Addr(), cfg.Pipe)
		if err := refreshAppsEntry(cfg); err != nil {
			log.Printf("rc: warning: could not update RigControl's version in Windows Installed apps: %v", err)
		}
		return func() error {
			err := svc.Stop()
			sup.Stop()
			log.Printf("rc: node stopped")
			return err
		}, nil
	}
	return runSCM(serviceName, start, sup.OnSession)
}
