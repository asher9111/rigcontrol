package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/power"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/session"
	"rigcontrol/internal/sysinfo"
)

func init() {
	Register(newInfoCmd)
	Register(newPsCmd)
	Register(newKillCmd)
	Register(newStartCmd)
	Register(newPowerCmd)
}

// machineArg validates a machine argument.
func machineArg(s string) (string, error) {
	m := strings.ToLower(s)
	if !rpath.ValidName(m) {
		return "", usageFail(fmt.Sprintf("invalid machine name %q", s))
	}
	return m, nil
}

func newInfoCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "info <machine>",
		Short: "Show a machine's OS, load, memory, user and monitors",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			info, err := n.client(machine).SysInfo(cmd.Context())
			if err != nil {
				return mapErr(err, machine)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, info)
			}
			user := info.LoggedInUser
			if user == "" {
				user = "-"
			}
			rows := [][]string{
				{"machine", machine},
				{"hostname", info.Hostname},
				{"os", strings.TrimSpace(info.OS + " " + info.Version)},
				{"uptime", info.Uptime.Truncate(time.Second).String()},
				{"cpu", strconv.FormatFloat(info.CPULoad, 'f', 0, 64) + " %"},
				{"memory", humanSize(info.RAMUsed) + " of " + humanSize(info.RAMTotal)},
				{"user", user},
				{"rc", info.RCVersion},
			}
			for _, m := range info.Monitors {
				s := fmt.Sprintf("#%d %dx%d at %d,%d", m.Index, m.Rect.W, m.Rect.H, m.Rect.X, m.Rect.Y)
				if m.Primary {
					s += " (primary)"
				}
				rows = append(rows, []string{"monitor", s})
			}
			for _, r := range rows {
				fmt.Fprintf(out, "%-9s %s\n", r[0], r[1])
			}
			return nil
		}),
	}
}

func newPsCmd(opts *Options) *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "ps <machine>",
		Short: "List processes on a machine",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			ps, err := n.client(machine).Processes(cmd.Context(), name)
			if err != nil {
				return mapErr(err, machine)
			}
			if ps == nil {
				ps = []sysinfo.Process{}
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, ps)
			}
			rows := make([][]string, 0, len(ps))
			for _, p := range ps {
				rows = append(rows, []string{strconv.Itoa(p.PID), p.Name, p.User,
					strconv.FormatFloat(p.CPUSeconds, 'f', 1, 64), humanSize(p.MemBytes), localTime(p.Started)})
			}
			printTable(out, []string{"PID", "NAME", "USER", "CPU_S", "MEM", "STARTED"}, rows)
			return nil
		}),
	}
	cmd.Flags().StringVar(&name, "name", "", "only processes whose name contains this text")
	return cmd
}

// exactImageMatches keeps the processes whose image name equals name,
// case-insensitively, with ".exe" optional on either side.
func exactImageMatches(ps []sysinfo.Process, name string) []sysinfo.Process {
	want := strings.TrimSuffix(strings.ToLower(name), ".exe")
	var out []sysinfo.Process
	for _, p := range ps {
		if strings.TrimSuffix(strings.ToLower(p.Name), ".exe") == want {
			out = append(out, p)
		}
	}
	return out
}

type killed struct {
	PID  int    `json:"pid"`
	Name string `json:"name,omitempty"`
}

func newKillCmd(opts *Options) *cobra.Command {
	var name string
	var yes bool
	cmd := &cobra.Command{
		Use:   "kill <machine> <pid> --yes | kill <machine> --name <image> --yes",
		Short: "Terminate a process (or every process matching a name)",
		Long: `Terminate a process on a machine. --yes is required: killing is not undoable.
With --name, every process whose image name equals the text is killed
(case-insensitive, ".exe" optional: notepad, notepad.exe and NOTEPAD.EXE match
the same processes). ps --name, by contrast, matches substrings.
System-critical processes and the rc node itself are refused.`,
		Example: "  rc kill rig 4321 --yes\n  rc kill rig --name notepad --yes",
		Args:    UsageArgs(cobra.RangeArgs(1, 2)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			pid := 0
			switch {
			case name != "" && len(args) == 2:
				return usageFail("give a PID or --name, not both")
			case name == "" && len(args) != 2:
				return usageFail("usage: rc kill <machine> <pid> --yes (or --name <text>)")
			case name == "":
				if pid, err = strconv.Atoi(args[1]); err != nil || pid <= 0 {
					return usageFail(fmt.Sprintf("invalid PID %q", args[1]))
				}
			}
			if !yes {
				return usageFail("refusing to kill without --yes")
			}
			ctx := cmd.Context()
			c := n.client(machine)
			targets := []killed{{PID: pid}}
			if name != "" {
				ps, err := c.Processes(ctx, name)
				if err != nil {
					return mapErr(err, machine)
				}
				ps = exactImageMatches(ps, name)
				if len(ps) == 0 {
					return fail(ExitError, "not_found", "no process named "+name)
				}
				targets = targets[:0]
				for _, p := range ps {
					targets = append(targets, killed{p.PID, p.Name})
				}
			}
			var done []killed
			var firstErr error
			for _, t := range targets {
				err := c.Kill(ctx, t.PID)
				switch {
				case err == nil:
					done = append(done, t)
					continue
				case errors.Is(err, sysinfo.ErrProtected):
					err = fail(ExitError, "protected", fmt.Sprintf("refusing to kill %d: protected system process", t.PID))
				case errors.Is(err, sysinfo.ErrNotFound):
					err = fail(ExitError, "not_found", fmt.Sprintf("no process %d", t.PID))
				default:
					err = mapErr(err, machine)
				}
				if firstErr == nil {
					firstErr = err
				}
				if len(targets) > 1 {
					warn(cmd, opts, "kill_failed", err.Error())
				}
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				if done == nil {
					done = []killed{}
				}
				if err := printJSON(out, map[string]any{"killed": done}); err != nil {
					return err
				}
			} else {
				for _, t := range done {
					if t.Name != "" {
						fmt.Fprintf(out, "killed %d (%s)\n", t.PID, t.Name)
					} else {
						fmt.Fprintf(out, "killed %d\n", t.PID)
					}
				}
			}
			return firstErr
		}),
	}
	cmd.Flags().StringVar(&name, "name", "", "kill every process whose name contains this text")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the kill")
	return cmd
}

func newStartCmd(opts *Options) *cobra.Command {
	var cwd string
	cmd := &cobra.Command{
		Use:   "start <machine> [--cwd <folder>] -- <program> [args...]",
		Short: "Start a program on a machine's desktop without waiting for it",
		Long: `Start a program in the logged-in user's desktop session on a machine, with its
own window, and return at once with its PID. Use it for GUI programs; use
` + "`rc exec`" + ` for commands whose output you want to see.`,
		Example: "  rc start rig -- notepad.exe C:\\notes.txt\n  rc start rig --cwd D:\\NINA -- NINA.exe",
		Args:    UsageArgs(cobra.MinimumNArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			if cmd.ArgsLenAtDash() != 1 || len(args) < 2 {
				return usageFail("usage: rc start <machine> [--cwd <folder>] -- <program> [args...] (the -- is required)")
			}
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			argv := args[1:]
			pid, err := n.client(machine).Start(cmd.Context(), argv, cwd)
			if errors.Is(err, session.ErrNoUserSession) {
				return fail(ExitError, "no_user_session", "nobody is logged in on "+machine+"; log in first (or use rc exec --as system for console programs)")
			}
			if err != nil {
				return mapErr(err, machine)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, map[string]int{"pid": pid})
			}
			fmt.Fprintf(out, "started %s on %s (pid %d)\n", argv[0], machine, pid)
			return nil
		}),
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "working folder on the machine")
	return cmd
}

func newPowerCmd(opts *Options) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "power <machine> reboot|shutdown|logoff --yes",
		Short: "Reboot, shut down or log off a machine (after 10 seconds)",
		Long: `Reboot or shut down a machine, or log off its console user. --yes is required:
the machine goes away. The action runs 10 seconds after the request is accepted.
A shut-down machine cannot be started again from here.`,
		Example: "  rc power rig reboot --yes\n  rc power rig logoff --yes",
		Args:    UsageArgs(cobra.ExactArgs(2)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			action := strings.ToLower(args[1])
			var done string
			switch action {
			case "reboot":
				done = "will reboot"
			case "shutdown":
				done = "will shut down"
			case "logoff":
				done = "will log off the current user"
			default:
				return usageFail(fmt.Sprintf("unknown action %q: use reboot, shutdown or logoff", args[1]))
			}
			if !yes {
				return usageFail("refusing to " + action + " without --yes")
			}
			err = n.client(machine).Power(cmd.Context(), action)
			if errors.Is(err, session.ErrNoUserSession) {
				return fail(ExitError, "no_user_session", "nobody is logged in on "+machine)
			}
			if err != nil {
				return mapErr(err, machine)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, map[string]any{"machine": machine, "action": action, "delay_s": int(power.Delay / time.Second)})
			}
			fmt.Fprintf(out, "%s %s in %d seconds\n", machine, done, int(power.Delay/time.Second))
			return nil
		}),
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the power action")
	return cmd
}
