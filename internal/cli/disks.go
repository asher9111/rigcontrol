package cli

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/disks"
)

func init() { Register(newDisksCmd) }

// diskRow is the JSON shape printed by `rc disks`.
type diskRow struct {
	Machine      string `json:"machine"`
	Root         string `json:"root"`
	Label        string `json:"label"`
	Type         string `json:"type"`
	FS           string `json:"fs"`
	Free         uint64 `json:"free"`
	Total        uint64 `json:"total"`
	Transferable bool   `json:"transferable"`
}

// disksTimeout bounds each machine's answer.
var disksTimeout = 15 * time.Second

func newDisksCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "disks [machine]",
		Short: "List the disks of a machine, or of all online machines",
		Args:  UsageArgs(cobra.MaximumNArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ctx := cmd.Context()
			var names []string
			if len(args) == 1 {
				names = []string{args[0]}
			} else {
				var ms []machineWire
				if err := n.local(ctx, http.MethodGet, "/local/machines", nil, &ms); err != nil {
					return mapErr(err, "")
				}
				for _, m := range ms {
					if m.Online && m.Member {
						names = append(names, m.Name)
					}
				}
			}
			type result struct {
				ds  []disks.Disk
				err error
			}
			res := make([]result, len(names))
			var wg sync.WaitGroup
			for i, name := range names {
				wg.Add(1)
				go func() {
					defer wg.Done()
					c, cancel := context.WithTimeout(ctx, disksTimeout)
					defer cancel()
					res[i].ds, res[i].err = n.client(name).Disks(c)
				}()
			}
			wg.Wait()

			rows := []diskRow{}
			var firstErr error
			answered := 0
			for i, name := range names {
				if res[i].err != nil {
					err := mapErr(res[i].err, name)
					if len(args) == 1 {
						return err
					}
					warn(cmd, opts, errorDoc(err, ExitError)["error"].Code, err.Error())
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				answered++
				for _, d := range res[i].ds {
					rows = append(rows, diskRow{name, d.Root, d.Label, d.Type, d.FS, d.Free, d.Total, d.Transferable})
				}
			}
			if answered == 0 && firstErr != nil {
				return WithCode(ExitUnreachable, firstErr)
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, rows)
			}
			trows := make([][]string, 0, len(rows))
			for _, r := range rows {
				xfer := "no"
				if r.Transferable {
					xfer = "yes"
				}
				trows = append(trows, []string{r.Machine, r.Root, dash(r.Label), r.Type, dash(r.FS), humanSize(r.Free), humanSize(r.Total), xfer})
			}
			printTable(out, []string{"MACHINE", "DISK", "LABEL", "TYPE", "FS", "FREE", "TOTAL", "TRANSFERABLE"}, trows)
			return nil
		}),
	}
}
