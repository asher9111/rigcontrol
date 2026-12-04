package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/spf13/cobra"

	"rigcontrol/internal/config"
	"rigcontrol/internal/winsvc"
)

// Seams for tests: nothing in tests installs a service or touches the PATH,
// the registry or the firewall.
var (
	serviceSystem = winsvc.System
	selfExe       = os.Executable
)

// adminConfig reads config.json for install/uninstall, which must not fall
// back to defaults: install would save them over the real configuration.
func adminConfig(opts *Options) (config.Config, error) {
	dir := opts.DataDir
	if dir == "" {
		dir = config.Default().DataDir
	}
	cfg, err := readConfig(dir)
	if errors.Is(err, fs.ErrPermission) {
		return cfg, fail(ExitError, "need_admin", "config.json is not readable by this account: run this in an admin console")
	}
	if err != nil {
		return cfg, fmt.Errorf("config: %w", err)
	}
	if opts.Pipe != "" {
		cfg.Pipe = opts.Pipe
	}
	return cfg, nil
}

// serviceErr gives install's and uninstall's known failures a code.
func serviceErr(cmd string, err error) error {
	switch {
	case errors.Is(err, winsvc.ErrNeedAdmin):
		return fail(ExitError, "need_admin", "rc service "+cmd+" changes the system: run this in an admin console")
	case errors.Is(err, winsvc.ErrConsoleNodeRunning):
		return fail(ExitError, "console_node_running", err.Error())
	}
	return err
}

func newServiceInstallCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Install or upgrade the RigControl service (admin console)",
		Long: "Copies rc.exe to " + winsvc.InstallDir + ", puts it on the system PATH, locks down the data\n" +
			"folder, adds the firewall rules and starts the RigControl service. Running it again\n" +
			"upgrades in place; this PC's keys and group membership are kept.",
		Args: UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := adminConfig(opts)
			if err != nil {
				return err
			}
			// Install reports the firewall rules itself; only problems are shown.
			m, e, err := serviceSystem(cfg, io.Discard, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			self, err := selfExe()
			if err != nil {
				return err
			}
			res, err := winsvc.Install(m, e, cfg, self)
			out := cmd.OutOrStdout()
			if !opts.JSON {
				for _, s := range res.Steps {
					fmt.Fprintln(out, "  "+s)
				}
			}
			if err != nil {
				return serviceErr("install", err)
			}
			for _, w := range res.Warnings {
				warn(cmd, opts, "install_warning", w)
			}
			if opts.JSON {
				return json.NewEncoder(out).Encode(map[string]any{
					"installed": true, "exe": res.Exe, "data_dir": res.DataDir,
					"steps": res.Steps, "warnings": res.Warnings,
				})
			}
			fmt.Fprint(out, "\nRigControl is installed and running.\n"+
				"What's next (in a new console, so rc is found on the PATH):\n"+
				"  if this is your main PC:  rc group create\n"+
				"  on every other PC:        run `rc group pair` on the main PC, then here: rc group join <main-pc> <code>\n")
			return nil
		},
	}
}

func newServiceUninstallCmd(opts *Options) *cobra.Command {
	var purge, yes bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the RigControl service (admin console); keeps the data folder",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if purge && !yes {
				return usageFail("--purge deletes the data folder with this PC's keys and group membership; add --yes to confirm")
			}
			cfg, err := adminConfig(opts)
			if err != nil {
				return err
			}
			m, e, err := serviceSystem(cfg, io.Discard, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			existed := m.Exists(serviceName)
			if err := winsvc.Uninstall(m, e, cfg.DataDir, purge); err != nil {
				return serviceErr("uninstall", err)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return json.NewEncoder(out).Encode(map[string]any{
					"uninstalled": true, "service_removed": existed, "data_dir": cfg.DataDir, "purged": purge,
				})
			}
			if existed {
				fmt.Fprintf(out, "  stopped and removed the %s service\n", serviceName)
			} else {
				fmt.Fprintf(out, "  the %s service was not installed\n", serviceName)
			}
			fmt.Fprintf(out, "  removed %s from the system PATH\n", winsvc.InstallDir)
			fmt.Fprintln(out, "  removed RigControl's Windows Firewall rules")
			if purge {
				fmt.Fprintf(out, "  deleted the data folder %s\n", cfg.DataDir)
			} else {
				fmt.Fprintf(out, "  kept the data folder %s (this PC's keys and group membership); --purge --yes deletes it\n", cfg.DataDir)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&purge, "purge", false, "also delete the data folder (keys, group membership)")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm --purge")
	return cmd
}

func newServiceStatusCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether the RigControl service is installed and answering",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			m, e, err := serviceSystem(cfg, io.Discard, io.Discard)
			if err != nil {
				return err
			}
			st := winsvc.Status(m, e)
			out := cmd.OutOrStdout()
			if opts.JSON {
				return json.NewEncoder(out).Encode(st)
			}
			ok := func(b bool, bad string) string {
				if b {
					return "ok"
				}
				return bad
			}
			state := st.State
			if !st.Installed {
				state = "not installed — run `rc service install` in an admin console"
			}
			fmt.Fprintf(out, "service:   %s\n", state)
			fmt.Fprintf(out, "version:   %s\n", dash(st.Version))
			fmt.Fprintf(out, "pipe:      %s\n", ok(st.PipeOK, "no answer on "+cfg.Pipe))
			fmt.Fprintf(out, "firewall:  %s\n", ok(st.FirewallOK, "rules missing — run `rc service install` in an admin console"))
			fmt.Fprintf(out, "path:      %s\n", ok(st.PathOK, winsvc.InstallDir+" is not on the system PATH"))
			return nil
		},
	}
}
