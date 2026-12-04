package cli

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func init() {
	Register(newMachinesCmd)
	Register(newAddCmd)
	Register(newRenameCmd)
	Register(newForgetCmd)
}

func newForgetCmd(opts *Options) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "forget <machine>",
		Short: "Remove a machine from this PC's list (e.g. one reinstalled with a new key)",
		Long: `Remove a machine from this PC's list of known machines, so a PC that was
reinstalled (and so has a new key) can join or be added again under its name.
This does not revoke the old key: if the old installation may still exist,
run ` + "`rc group revoke <machine> --yes`" + ` first.`,
		Args: UsageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return usageFail("forgetting " + args[0] + " removes it from this PC's list — add --yes to confirm")
			}
			n, err := dialNode(opts)
			if err != nil {
				return err
			}
			defer n.close()
			var res struct {
				Name        string `json:"name"`
				Fingerprint string `json:"fingerprint"`
			}
			if err := n.local(cmd.Context(), http.MethodPost, "/local/peers/forget", map[string]string{"machine": args[0]}, &res); err != nil {
				return mapErr(err, args[0])
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "forgot %s\n", res.Name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm")
	return cmd
}

// machineWire is a row of the local API's /local/machines.
type machineWire struct {
	Name        string     `json:"name"`
	Alias       string     `json:"alias"`
	Fingerprint string     `json:"fingerprint"`
	Addr        string     `json:"addr"`
	Online      bool       `json:"online"`
	Version     string     `json:"version"`
	LastSeen    *time.Time `json:"last_seen"`
	Member      bool       `json:"member"`
	Self        bool       `json:"self"`
	Addrs       []string   `json:"addrs"` // this PC only
}

// machineRow is the JSON shape printed by `rc machines` and `rc add`.
type machineRow struct {
	Name        string     `json:"name"`
	Alias       string     `json:"alias"`
	Fingerprint string     `json:"fingerprint"`
	Addr        string     `json:"addr"`
	Online      bool       `json:"online"`
	Version     string     `json:"version"`
	LastSeen    *time.Time `json:"last_seen"`
	Member      bool       `json:"member"`
}

func (m machineWire) row() machineRow {
	return machineRow{m.Name, m.Alias, m.Fingerprint, m.Addr, m.Online, m.Version, m.LastSeen, m.Member}
}

func machineStatus(m machineWire) string {
	s := "offline"
	switch {
	case !m.Member:
		s = "not a member"
	case m.Online:
		s = "online"
	}
	if m.Self {
		s += " (this PC)"
	}
	return s
}

func newMachinesCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "machines",
		Short: "List the machines in your group and whether they are online",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			n, err := dialNode(opts)
			if err != nil {
				return err
			}
			defer n.close()
			var ms []machineWire
			if err := n.local(cmd.Context(), http.MethodGet, "/local/machines", nil, &ms); err != nil {
				return mapErr(err, "")
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				rows := make([]machineRow, 0, len(ms))
				for _, m := range ms {
					rows = append(rows, m.row())
				}
				return printJSON(out, rows)
			}
			var rows [][]string
			for _, m := range ms {
				seen := "-"
				if m.LastSeen != nil {
					seen = localTime(*m.LastSeen)
				}
				addr := m.Addr
				if len(m.Addrs) > 0 {
					addr = strings.Join(m.Addrs, ", ")
				}
				rows = append(rows, []string{m.Name, dash(m.Alias), machineStatus(m), dash(addr), dash(m.Version), seen})
			}
			printTable(out, []string{"NAME", "ALIAS", "STATUS", "ADDRESS", "VERSION", "LAST SEEN"}, rows)
			return nil
		},
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newAddCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "add <ip-or-host[:port]>",
		Short: "Add a group machine by address (for networks where discovery cannot see it)",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := dialNode(opts)
			if err != nil {
				return err
			}
			defer n.close()
			var m machineWire
			if err := n.local(cmd.Context(), http.MethodPost, "/local/peers/add", map[string]string{"addr": args[0]}, &m); err != nil {
				return mapErr(err, args[0])
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), m.row())
			}
			fmt.Fprintf(cmd.OutOrStdout(), "added %s (%s)\n", m.Name, m.Addr)
			return nil
		},
	}
}

func newRenameCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <machine> <alias>",
		Short: "Give a machine a short alias usable in paths (alias:path)",
		Args:  UsageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := dialNode(opts)
			if err != nil {
				return err
			}
			defer n.close()
			var res struct {
				Name  string `json:"name"`
				Alias string `json:"alias"`
			}
			if err := n.local(cmd.Context(), http.MethodPost, "/local/peers/rename",
				map[string]string{"name": args[0], "alias": args[1]}, &res); err != nil {
				return mapErr(err, args[0])
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			if res.Alias == "" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s has no alias\n", res.Name)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "%s is now also known as %s\n", res.Name, res.Alias)
			}
			return nil
		},
	}
}
