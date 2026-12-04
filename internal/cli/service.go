package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/firewall"
	"rigcontrol/internal/service"
	"rigcontrol/internal/session"
	"rigcontrol/internal/winsvc"
)

// serviceName is the SCM name of the Windows service.
const serviceName = "RigControl"

// Seams for tests: nothing in tests talks to the SCM.
var (
	isService = winsvc.IsService
	runSCM    = winsvc.Run
)

// serviceDesktop is the Desktop of service mode. A session-0 service cannot
// see the user's screen, so the in-process backend must not be used; Task 9
// replaces this with the session agent's client.
var serviceDesktop = desktop.Unavailable

func init() { Register(newServiceCmd) }

func newServiceCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Run the RigControl node",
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
	cmd.AddCommand(run)
	return cmd
}

// loadConfig reads config.json from --data-dir (default: RC_DATA_DIR or the
// built-in data directory) and applies --pipe.
func loadConfig(opts *Options) (config.Config, error) {
	dir := opts.DataDir
	if dir == "" {
		dir = config.Default().DataDir
	}
	cfg, err := config.Load(dir)
	if err != nil {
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
// the logged-in user, and the desktop is unavailable until the session agent
// backs it.
func serviceOptions() []service.Option {
	return []service.Option{
		service.WithLauncher(session.NewWTS()),
		service.WithDesktop(serviceDesktop()),
	}
}

// onSession receives the SCM's session change events (WTS_* event, session
// id). It is a placeholder for Task 9, which starts and stops the session
// agent from here.
func onSession(event, sessionID uint32) {}

// runAsService runs the node under the SCM. Stderr goes nowhere in service
// mode, so everything is written to <DataDir>\service.log.
func runAsService(opts *Options, withFirewall bool) error {
	dir := opts.DataDir
	if dir == "" {
		dir = config.Default().DataDir
	}
	lw, err := openServiceLog(dir, serviceLogMax, serviceLogKeep)
	if err != nil {
		return err
	}
	defer lw.Close()
	log.SetOutput(lw)
	log.SetFlags(log.LstdFlags)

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
	start := func(ctx context.Context) (func() error, error) {
		svc, err := service.Start(ctx, cfg, serviceOptions()...)
		if err != nil {
			return nil, err
		}
		if withFirewall {
			firewall.Ensure(cfg.Port, cfg.DiscoveryPort, lw, lw)
		}
		log.Printf("rc: node %s (fingerprint %s) started; peer API on %s, control pipe %s",
			svc.Name(), svc.Trust().Fingerprint(), svc.Addr(), cfg.Pipe)
		return func() error {
			err := svc.Stop()
			log.Printf("rc: node stopped")
			return err
		}, nil
	}
	return runSCM(serviceName, start, onSession)
}
