package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"rigcontrol/internal/acl"
	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/firewall"
	"rigcontrol/internal/service"
	"rigcontrol/internal/session"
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
	agentDesktop  = desktop.NewLocal
	secureDataDir = acl.SecureDataDir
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
	cmd.AddCommand(run, newServiceInstallCmd(opts), newServiceUninstallCmd(opts), newServiceStatusCmd(opts))
	return cmd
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
	return desktop.ServeAgent(ctx, ln, agentDesktop())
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
	dir := opts.DataDir
	if dir == "" {
		dir = config.Default().DataDir
	}
	cfg, err := readConfig(dir)
	if errors.Is(err, fs.ErrPermission) {
		// Not readable by this user (a locked-down data folder): the
		// defaults still find the control pipe.
		cfg = config.Default()
		cfg.DataDir = dir
		warnConfigUnreadable(opts, "config.json is not readable by this account; using defaults")
	} else if err != nil {
		return cfg, fmt.Errorf("config: %w", err)
	}
	if opts.Pipe != "" {
		cfg.Pipe = opts.Pipe
	}
	return cfg, nil
}

func runService(ctx context.Context, cmd *cobra.Command, opts *Options, cfg config.Config, withFirewall bool) error {
	svc, err := service.Start(ctx, cfg)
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
	return []service.Option{
		service.WithLauncher(session.NewWTS()),
		service.WithDesktop(desktop.NewAgentClient(sup.Dial)),
	}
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
	sup := winsvc.NewSupervisor(spawnAgent, exe)
	sup.ActiveSession = agentSession
	start := func(ctx context.Context) (func() error, error) {
		sup.Start(ctx)
		svc, err := service.Start(ctx, cfg, serviceOptions(sup)...)
		if err != nil {
			sup.Stop()
			return nil, err
		}
		if withFirewall {
			firewall.Ensure(cfg.Port, cfg.DiscoveryPort, lw, lw)
		}
		log.Printf("rc: node %s (fingerprint %s) started; peer API on %s, control pipe %s",
			svc.Name(), svc.Trust().Fingerprint(), svc.Addr(), cfg.Pipe)
		return func() error {
			err := svc.Stop()
			sup.Stop()
			log.Printf("rc: node stopped")
			return err
		}, nil
	}
	return runSCM(serviceName, start, sup.OnSession)
}
