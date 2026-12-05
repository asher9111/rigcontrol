package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
	// The service (started in System32) needs an absolute folder.
	dir, err := filepath.Abs(dir)
	if err != nil {
		return config.Config{}, fmt.Errorf("data folder: %w", err)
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
	var setupExe string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install or upgrade the RigControl service (admin console)",
		Long: "Copies rc.exe to " + winsvc.InstallDir + " (and rc-viewer.exe too, if it sits next to rc.exe, with a\n" +
			"Start-menu shortcut), puts it on the system PATH, locks down the data\n" +
			"folder, adds the firewall rules and starts the RigControl service. Running it again\n" +
			"upgrades in place; this PC's keys and group membership are kept.",
		Args: UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := adminConfig(opts)
			if err != nil {
				return err
			}
			// Install reports the firewall rules itself; only problems are
			// shown, and under --json they become warnings.
			var fwProblems bytes.Buffer
			fwErr := cmd.ErrOrStderr()
			if opts.JSON {
				fwErr = &fwProblems
			}
			m, e, err := serviceSystem(cfg, io.Discard, fwErr)
			if err != nil {
				return err
			}
			self, err := selfExe()
			if err != nil {
				return err
			}
			// Steps are printed as they happen: an install takes a while, and
			// a silent console looks frozen.
			out := cmd.OutOrStdout()
			var progress func(string)
			if !opts.JSON {
				progress = func(s string) { fmt.Fprintln(out, "  "+s) }
			}
			res, err := winsvc.InstallWithProgress(m, e, cfg, self, setupExe, progress)
			for _, l := range strings.Split(fwProblems.String(), "\n") {
				if l = strings.TrimSpace(l); l != "" {
					res.Warnings = append(res.Warnings, l)
				}
			}
			if err != nil {
				err = serviceErr("install", err)
				if !opts.JSON {
					return err
				}
				// The JSON error also says how far install got.
				code := exitCodeFor(err)
				_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(map[string]any{
					"error": errorDoc(err, code)["error"], "steps": res.Steps, "warnings": res.Warnings,
				})
				return ExitWith(code)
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
				"What's next: open RigControl Viewer (Start menu). On each further PC, click Join under\n"+
				"\"RigControl PCs on your network\", compare the code, then click Allow on the other PC.\n"+
				"The same from a console (a new one, so rc is found on the PATH):\n"+
				"  rc group join <pc-name>, then rc group allow <name> on the other PC\n"+
				"  for scripts or PCs with no screen: rc group create, rc group pair, rc group join <main-pc> <code>\n")
			return nil
		},
	}
	// RigControl Setup passes its own path: it is kept as rc-setup.exe, the
	// uninstaller Windows' Installed apps runs.
	cmd.Flags().StringVar(&setupExe, "setup-exe", "", "the RigControl Setup program that runs this install")
	_ = cmd.Flags().MarkHidden("setup-exe")
	return cmd
}

func newServiceUninstallCmd(opts *Options) *cobra.Command {
	var purge, yes, fromSetup bool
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
			listed := e.UninstallEntryExists()
			res, err := winsvc.Uninstall(m, e, cfg.DataDir, purge)
			if err != nil {
				return serviceErr("uninstall", err)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return json.NewEncoder(out).Encode(map[string]any{
					"uninstalled": true, "service_removed": existed, "data_dir": cfg.DataDir, "purged": purge,
					"program_folder_kept": winsvc.InstallDir, "warnings": res.Warnings,
				})
			}
			for _, w := range res.Warnings {
				warn(cmd, opts, "uninstall_warning", w)
			}
			if existed {
				fmt.Fprintf(out, "  stopped and removed the %s service\n", serviceName)
			} else {
				fmt.Fprintf(out, "  the %s service was not installed\n", serviceName)
			}
			fmt.Fprintf(out, "  removed %s from the system PATH\n", winsvc.InstallDir)
			fmt.Fprintln(out, "  removed RigControl's Windows Firewall rules")
			fmt.Fprintln(out, "  removed the Start-menu shortcut for the viewer")
			if listed {
				fmt.Fprintln(out, "  removed RigControl from Windows Installed apps")
			}
			if purge {
				fmt.Fprintf(out, "  deleted the data folder %s\n", cfg.DataDir)
			} else {
				fmt.Fprintf(out, "  kept the data folder %s (this PC's keys and group membership); --purge --yes deletes it\n", cfg.DataDir)
			}
			if fromSetup {
				return nil // RigControl Setup removes the program folder itself
			}
			// rc.exe may be the very program running this command, which
			// Windows cannot delete (rc-viewer.exe may be running too).
			fmt.Fprintf(out, "  left the program folder %s (rc.exe and rc-viewer.exe); to remove it, close this console and in a new admin console run:\n"+
				"    rmdir /s /q \"%s\"\n", winsvc.InstallDir, winsvc.InstallDir)
			return nil
		},
	}
	cmd.Flags().BoolVar(&purge, "purge", false, "also delete the data folder (keys, group membership)")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm --purge")
	// RigControl Setup's uninstall removes the program folder after this.
	cmd.Flags().BoolVar(&fromSetup, "from-setup", false, "run by RigControl Setup")
	_ = cmd.Flags().MarkHidden("from-setup")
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
			fmt.Fprintf(out, "ctrl+alt+del: %s\n", ok(st.SASOK, "not allowed for the service — run `rc service install` in an admin console"))
			fmt.Fprintf(out, "viewer:    %s\n", ok(st.ViewerOK, "not installed — put rc-viewer.exe next to rc.exe and run `rc service install` in an admin console"))
			fmt.Fprintf(out, "installed apps: %s\n", ok(st.AppsEntryOK, "not listed — install with RigControl Setup to uninstall from Windows Settings"))
			fmt.Fprintf(out, "program files: %s\n", ok(st.ProgramFilesOK, "warning: "+st.ProgramFilesWarning))
			return nil
		},
	}
}
