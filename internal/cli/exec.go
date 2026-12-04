package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/rpath"
)

func init() { Register(newExecCmd) }

func newExecCmd(opts *Options) *cobra.Command {
	var as, cwd, timeout string
	var detach bool
	cmd := &cobra.Command{
		Use:   "exec <machine> [flags] -- <command> [args...]",
		Short: "Run a command on a machine and show its output",
		Long: `Run a command on a machine. Its output is shown here and ` + "`rc exec`" + ` exits with
the command's own exit code. Press Ctrl+C to leave it running on the machine
(follow it again with ` + "`rc output <machine/id> --follow`" + `).`,
		Example: "  rc exec rig -- cmd /c dir D:\\NINA\n  rc exec rig --timeout 10m -- powershell -File C:\\scripts\\backup.ps1",
		Args:    UsageArgs(cobra.MinimumNArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			dash := cmd.ArgsLenAtDash()
			if dash != 1 || len(args) < 2 {
				return usageFail("usage: rc exec <machine> [flags] -- <command> [args...] (the -- is required)")
			}
			machine, argv := strings.ToLower(args[0]), args[1:]
			if !rpath.ValidName(machine) {
				return usageFail(fmt.Sprintf("invalid machine name %q", args[0]))
			}
			if as != "user" && as != "system" {
				return usageFail(fmt.Sprintf("invalid --as %q (use user or system)", as))
			}
			if timeout != "" {
				if d, err := time.ParseDuration(timeout); err != nil || d <= 0 {
					return usageFail(fmt.Sprintf("invalid --timeout %q (use e.g. 30s or 10m)", timeout))
				}
			}
			j, err := submitJob(cmd.Context(), n, machine, jobs.Spec{Kind: jobs.KindExec,
				Exec: &jobs.ExecSpec{Argv: argv, Cwd: cwd, Timeout: timeout, As: as}})
			if err != nil {
				return err
			}
			return startedJob(cmd, opts, n, machine, j, detach)
		}),
	}
	fl := cmd.Flags()
	fl.StringVar(&as, "as", "user", "run as user or system")
	fl.StringVar(&cwd, "cwd", "", "working folder on the machine")
	fl.StringVar(&timeout, "timeout", "", "stop the command after this long, e.g. 10m")
	fl.BoolVar(&detach, "detach", false, "start the command and return immediately")
	return cmd
}
