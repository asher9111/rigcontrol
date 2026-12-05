package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/xfer"
)

func init() {
	Register(func(o *Options) *cobra.Command {
		return newTransferCmd(o, "pull <machine:src> <local-dst>", "Copy a file or folder from a machine to this PC", pullArgs)
	})
	Register(func(o *Options) *cobra.Command {
		return newTransferCmd(o, "push <local-src> <machine:dst>", "Copy a file or folder from this PC to a machine", pushArgs)
	})
	Register(func(o *Options) *cobra.Command {
		return newTransferCmd(o, "cp <machine:src> <machine:dst>", "Copy a file or folder between two machines (they talk directly)", nil)
	})
}

// transferFlags are the flags shared by pull, push and cp.
type transferFlags struct {
	glob, newer, limit string
	recursive          bool
	checksum, detach   bool
	parallel           int
}

// pullArgs and pushArgs check which side of the copy must be on this PC.
func pullArgs(src, dst string) error {
	if m, _, _ := rpath.Parse(src); m == "" {
		return usageFail("pull needs a machine:path source; use `rc cp` for copies on this PC")
	}
	if m, _, _ := rpath.Parse(dst); m != "" {
		return usageFail("pull copies to this PC, so the destination must be a local path; use `rc cp` between machines")
	}
	return nil
}

func pushArgs(src, dst string) error {
	if m, _, _ := rpath.Parse(src); m != "" {
		return usageFail("push copies from this PC, so the source must be a local path; use `rc cp` between machines")
	}
	if m, _, _ := rpath.Parse(dst); m == "" {
		return usageFail("push needs a machine:path destination")
	}
	return nil
}

// newTransferCmd builds pull, push or cp. Every transfer is a pull job on the
// destination machine, with the source machine set in the job.
func newTransferCmd(opts *Options, use, short string, check func(src, dst string) error) *cobra.Command {
	var f transferFlags
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long: short + `.

The copy runs as a job on the destination machine and keeps going if you press
Ctrl+C or lose the connection; follow it again with ` + "`rc wait <machine/id>`" + `.
A folder is copied with everything below it. Files already there with the same
size and time are skipped (--checksum compares contents instead).`,
		Args: UsageArgs(cobra.ExactArgs(2)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			if check != nil {
				if err := check(args[0], args[1]); err != nil {
					return err
				}
			}
			return runTransfer(cmd, opts, n, args[0], args[1], f)
		}),
	}
	fl := cmd.Flags()
	fl.StringVar(&f.glob, "glob", "", "only names matching this pattern, e.g. *.fits")
	fl.StringVar(&f.newer, "newer", "", "only files modified within this long, e.g. 18h or 2d")
	fl.BoolVarP(&f.recursive, "recursive", "r", false, "include subfolders (always on when the source is a folder)")
	fl.BoolVar(&f.checksum, "checksum", false, "decide what to skip by comparing contents, not size and time")
	fl.StringVar(&f.limit, "limit", "", "limit the speed, e.g. 50MB/s")
	fl.IntVar(&f.parallel, "parallel", 0, "files copied at the same time (default 4)")
	fl.BoolVar(&f.detach, "detach", false, "start the copy and return immediately")
	return cmd
}

func runTransfer(cmd *cobra.Command, opts *Options, n *node, srcArg, dstArg string, f transferFlags) error {
	d, err := parseNewer(f.newer)
	if err != nil {
		return err
	}
	limit, err := parseRate(f.limit)
	if err != nil {
		return err
	}
	if f.parallel < 0 {
		return usageFail("--parallel must be 1 or more")
	}
	ctx := cmd.Context()
	srcM, srcP, err := resolveArg(ctx, n, srcArg)
	if err != nil {
		return err
	}
	dstM, dstP, err := resolveArg(ctx, n, dstArg)
	if err != nil {
		return err
	}
	// The job runs on the destination (see xfer.Copy).
	j, err := xfer.Copy(ctx, xferNode{n}, rpath.Path{Machine: srcM, Path: srcP}, dstM, dstP, xfer.Options{
		Glob: f.glob, Newer: d, Checksum: f.checksum, LimitBps: limit, Parallel: f.parallel,
	})
	if err != nil {
		var me *xfer.MachineError
		if errors.As(err, &me) {
			return mapErr(me.Err, me.Machine)
		}
		return mapErr(err, dstM)
	}
	dstM = j.Machine
	return startedJob(cmd, opts, n, dstM, j, f.detach)
}

// xferNode adapts the CLI's node to xfer.NodeAPI.
type xferNode struct{ n *node }

func (x xferNode) Client(machine string) *peerapi.Client { return x.n.client(machine) }

func (x xferNode) Resolve(ctx context.Context, machine string) (localapi.Resolved, error) {
	return x.n.resolveMachine(ctx, machine) // errors are already CLI errors; mapErr passes them on
}

// submitJob submits spec on machine.
func submitJob(ctx context.Context, n *node, machine string, spec jobs.Spec) (*jobs.Job, error) {
	j, err := n.client(machine).SubmitJob(ctx, spec)
	if err != nil {
		return nil, mapErr(err, machine)
	}
	return j, nil
}

var rateRe = regexp.MustCompile(`^([0-9]*\.?[0-9]+)\s*([a-zA-Z]*)\s*(?:/\s*[sS])?$`)

var rateUnits = map[string]float64{
	"": 1, "b": 1,
	"k": 1e3, "kb": 1e3, "m": 1e6, "mb": 1e6, "g": 1e9, "gb": 1e9,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30,
}

// parseRate parses --limit such as "50MB/s" into bytes per second (KB, MB, GB
// are powers of 1000 like the sizes rc prints; KiB, MiB, GiB powers of 1024).
// "" means no limit.
func parseRate(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	bad := func() error {
		return usageFail(fmt.Sprintf("invalid --limit %q (use e.g. 50MB/s, 800KB/s or 1GB/s)", s))
	}
	m := rateRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, bad()
	}
	mult, ok := rateUnits[strings.ToLower(m[2])]
	v, err := strconv.ParseFloat(m[1], 64)
	if !ok || err != nil || v <= 0 || v*mult < 1 || v*mult > math.MaxInt64/2 {
		return 0, bad()
	}
	return int64(v * mult), nil
}
