package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"rigcontrol/internal/config"
	"rigcontrol/internal/firewall"
	"rigcontrol/internal/service"
)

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
