package cli

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/audit"
)

func init() { Register(newLogCmd) }

func newLogCmd(opts *Options) *cobra.Command {
	var since string
	cmd := &cobra.Command{
		Use:   "log [machine]",
		Short: "Show what was done on a machine (its audit log; default this PC)",
		Args:  UsageArgs(cobra.MaximumNArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			d, err := parseSpan("--since", since)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			machine := ""
			if len(args) == 1 {
				machine = strings.ToLower(args[0])
			} else if machine, err = n.selfName(ctx); err != nil {
				return err
			}
			var from time.Time
			if d > 0 {
				from = time.Now().Add(-d)
			}
			evs, err := n.client(machine).Audit(ctx, from)
			if err != nil {
				return mapErr(err, machine)
			}
			sort.SliceStable(evs, func(i, k int) bool { return evs[i].Time.Before(evs[k].Time) })
			if evs == nil {
				evs = []audit.Event{}
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, evs)
			}
			rows := make([][]string, 0, len(evs))
			for _, e := range evs {
				who := e.Peer
				if who == "" {
					who = "-"
				}
				rows = append(rows, []string{localTime(e.Time), who, strings.TrimPrefix(e.Action, http.MethodGet+" "), e.Result, argSummary(e.Args)})
			}
			printTable(out, []string{"TIME", "WHO", "ACTION", "RESULT", "DETAILS"}, rows)
			return nil
		}),
	}
	cmd.Flags().StringVar(&since, "since", "", "only events within this long, e.g. 24h or 2d")
	return cmd
}

// argSummary renders audit arguments as k=v pairs in key order.
func argSummary(args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, args[k]))
	}
	return strings.Join(parts, " ")
}
