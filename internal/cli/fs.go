package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/rpath"
)

func init() {
	Register(newLsCmd)
	Register(newStatCmd)
	Register(newMkdirCmd)
	Register(newMvCmd)
	Register(newRmCmd)
}

// resolveArg parses machine:path. A path without a machine prefix is local
// (this node): the machine becomes this node's name and a relative path is
// made absolute against the CLI's working directory.
func resolveArg(ctx context.Context, n *node, arg string) (machine, path string, err error) {
	machine, path, err = rpath.Parse(arg)
	if err != nil {
		return "", "", usageFail(fmt.Sprintf("invalid path %q: %v", arg, err))
	}
	if machine != "" {
		return machine, path, nil
	}
	if machine, err = n.selfName(ctx); err != nil {
		return "", "", err
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", "", usageFail(fmt.Sprintf("invalid path %q: %v", arg, err))
	}
	return machine, path, nil
}

// parseNewer parses --newer: a Go duration ("90m", "18h") or whole days ("2d").
func parseNewer(s string) (time.Duration, error) { return parseSpan("--newer", s) }

// parseSpan parses the value of a duration flag; "" is zero.
func parseSpan(flag, s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		if n, err = strconv.Atoi(days); err == nil {
			d = time.Duration(n) * 24 * time.Hour
		}
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil || d <= 0 {
		return 0, usageFail(fmt.Sprintf("invalid %s %q (use e.g. 90m, 18h or 2d)", flag, s))
	}
	return d, nil
}

// withNode dials the node for a command body.
func withNode(opts *Options, f func(cmd *cobra.Command, n *node, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		n, err := dialNode(opts)
		if err != nil {
			return err
		}
		defer n.close()
		return f(cmd, n, args)
	}
}

type entryRow struct {
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Size  int64     `json:"size"`
	Mtime time.Time `json:"mtime"`
	IsDir bool      `json:"is_dir"`
}

func rowOf(e fsops.Entry) entryRow { return entryRow{e.Name, e.Path, e.Size, e.Mtime.UTC(), e.IsDir} }

func newLsCmd(opts *Options) *cobra.Command {
	var glob, newer string
	var recursive bool
	cmd := &cobra.Command{
		Use:   "ls <machine:path>",
		Short: "List a directory on a machine (a path without a machine is on this PC)",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			d, err := parseNewer(newer)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			machine, path, err := resolveArg(ctx, n, args[0])
			if err != nil {
				return err
			}
			es, err := n.client(machine).List(ctx, path, fsops.ListOptions{Glob: glob, Newer: d, Recursive: recursive})
			if err != nil {
				return mapErr(err, machine)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				rows := make([]entryRow, 0, len(es))
				for _, e := range es {
					rows = append(rows, rowOf(e))
				}
				return printJSON(out, rows)
			}
			rows := make([][]string, 0, len(es))
			for _, e := range es {
				name, size := e.Name, humanSize(uint64(max(e.Size, 0)))
				if recursive {
					name = e.Path
				}
				if e.IsDir {
					name += string(filepath.Separator)
					size = "-"
				}
				rows = append(rows, []string{name, size, localTime(e.Mtime)})
			}
			printTable(out, []string{"NAME", "SIZE", "MODIFIED"}, rows)
			return nil
		}),
	}
	cmd.Flags().StringVar(&glob, "glob", "", "only names matching this pattern, e.g. *.fits")
	cmd.Flags().StringVar(&newer, "newer", "", "only files modified within this long, e.g. 18h")
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "list files in all subfolders")
	return cmd
}

func newStatCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "stat <machine:path>",
		Short: "Show size and modification time of one file or folder",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ctx := cmd.Context()
			machine, path, err := resolveArg(ctx, n, args[0])
			if err != nil {
				return err
			}
			e, err := n.client(machine).Stat(ctx, path)
			if err != nil {
				return mapErr(err, machine)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, rowOf(e))
			}
			kind := "file"
			if e.IsDir {
				kind = "folder"
			}
			fmt.Fprintf(out, "path:     %s:%s\ntype:     %s\nsize:     %s (%d bytes)\nmodified: %s\n",
				machine, e.Path, kind, humanSize(uint64(max(e.Size, 0))), e.Size, localTime(e.Mtime))
			return nil
		}),
	}
}

func newMkdirCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "mkdir <machine:path>",
		Short: "Create a folder (and any missing parents)",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ctx := cmd.Context()
			machine, path, err := resolveArg(ctx, n, args[0])
			if err != nil {
				return err
			}
			if err := n.client(machine).Mkdir(ctx, path); err != nil {
				return mapErr(err, machine)
			}
			return printDone(cmd, opts, map[string]any{"machine": machine, "path": path}, "created "+machine+":"+path)
		}),
	}
}

func newMvCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "mv <machine:src> <machine:dst>",
		Short: "Rename or move a file or folder within one machine (use `rc cp` between machines)",
		Args:  UsageArgs(cobra.ExactArgs(2)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ctx := cmd.Context()
			m1, src, err := resolveArg(ctx, n, args[0])
			if err != nil {
				return err
			}
			m2, dst, err := resolveArg(ctx, n, args[1])
			if err != nil {
				return err
			}
			if m1 != m2 {
				return usageFail(fmt.Sprintf("mv works on the same machine only (%s vs %s); to copy between machines use `rc cp`", m1, m2))
			}
			if err := n.client(m1).Move(ctx, src, dst); err != nil {
				return mapErr(err, m1)
			}
			return printDone(cmd, opts, map[string]any{"machine": m1, "src": src, "dst": dst},
				fmt.Sprintf("moved %s:%s to %s", m1, src, dst))
		}),
	}
}

func newRmCmd(opts *Options) *cobra.Command {
	var recursive, yes bool
	cmd := &cobra.Command{
		Use:   "rm <machine:path>",
		Short: "Delete a file or folder (needs --yes; folders need -r)",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			if !yes {
				return usageFail("rm deletes for good and nothing was deleted — add --yes to confirm")
			}
			ctx := cmd.Context()
			machine, path, err := resolveArg(ctx, n, args[0])
			if err != nil {
				return err
			}
			if err := n.client(machine).Remove(ctx, path, recursive); err != nil {
				return mapErr(err, machine)
			}
			return printDone(cmd, opts, map[string]any{"machine": machine, "path": path, "removed": true},
				"removed "+machine+":"+path)
		}),
	}
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "delete a folder and everything in it")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the deletion")
	return cmd
}

// printDone prints a mutation's result: v as JSON, or msg.
func printDone(cmd *cobra.Command, opts *Options, v map[string]any, msg string) error {
	if opts.JSON {
		return printJSON(cmd.OutOrStdout(), v)
	}
	fmt.Fprintln(cmd.OutOrStdout(), msg)
	return nil
}
