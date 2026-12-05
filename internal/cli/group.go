package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
)

func init() { Register(newGroupCmd) }

type groupInfo struct {
	Member            bool   `json:"member"`
	Name              string `json:"name"`
	CAHolder          bool   `json:"ca_holder"`
	RevocationVersion int    `json:"revocation_version"`
	Revoked           int    `json:"revoked"`
}

type selfWire struct {
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	Version     string    `json:"version"`
	Addr        string    `json:"addr"`
	Addrs       []string  `json:"addrs"`
	Group       groupInfo `json:"group"`
}

// groupConflict maps the local API's 409 "exists" to msg (it explains --force).
func groupConflict(err error, target, msg string) error {
	var pe *peerapi.Error
	if errors.As(err, &pe) && pe.Status == http.StatusConflict && pe.Code == peerapi.CodeExists {
		return fail(ExitError, pe.Code, msg)
	}
	return mapErr(err, target)
}

// groupedCode shows an 8-character pairing code as ABCD-2345.
func groupedCode(c string) string {
	if len(c) == 8 {
		return c[:4] + "-" + c[4:]
	}
	return c
}

// cleanCode accepts a code typed with dashes, spaces or in lower case.
func cleanCode(c string) string {
	c = strings.NewReplacer("-", "", " ", "").Replace(c)
	return strings.ToUpper(c)
}

func newGroupCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "group",
		Short: "Create, join and manage the household group",
		Args:  UsageArgs(cobra.NoArgs),
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}

	// run dials the node and runs f with it.
	run := func(f func(cmd *cobra.Command, n *node, args []string) error) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			n, err := dialNode(opts)
			if err != nil {
				return err
			}
			defer n.close()
			return f(cmd, n, args)
		}
	}
	needYes := func(yes bool, what string) error {
		if !yes {
			return usageFail(what + " — add --yes to confirm")
		}
		return nil
	}

	var forceCreate bool
	create := &cobra.Command{
		Use:   "create [name]",
		Short: "Create a new group on this PC (this PC becomes the CA holder)",
		Args:  UsageArgs(cobra.MaximumNArgs(1)),
		RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			var res selfWire
			err := n.local(cmd.Context(), http.MethodPost, "/local/group/create", map[string]any{"name": name, "force": forceCreate}, &res)
			if err != nil {
				return groupConflict(err, "", "this PC is already in a group. Creating a new one replaces it and every other machine must re-join; add --force to do that")
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), res.Group)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created group %q; this PC (%s) holds the group CA key\nuse `rc group pair` to add another PC\n", res.Group.Name, res.Name)
			return nil
		}),
	}
	create.Flags().BoolVar(&forceCreate, "force", false, "replace the group this PC is already in")

	pair := &cobra.Command{
		Use:   "pair",
		Short: "Print a one-time pairing code for another PC to join (valid 10 minutes)",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: run(func(cmd *cobra.Command, n *node, _ []string) error {
			var res struct {
				Code    string    `json:"code"`
				Expires time.Time `json:"expires"`
			}
			if err := n.local(cmd.Context(), http.MethodPost, "/local/group/pair-code", struct{}{}, &res); err != nil {
				return mapErr(err, "")
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, res)
			}
			fmt.Fprintf(out, "pairing code: %s\nexpires at %s (3 attempts)\n", groupedCode(res.Code), localTime(res.Expires))
			var s selfWire
			if n.local(cmd.Context(), http.MethodGet, "/local/self", nil, &s) != nil {
				return nil
			}
			io.WriteString(out, joinHints(s.Addrs, groupedCode(res.Code)))
			return nil
		}),
	}

	var forceJoin, yesJoin bool
	join := &cobra.Command{
		Use:   "join <machine> | join <host[:port]> <code>",
		Short: "Ask a PC on the network to let this PC into its group, or join with a pairing code",
		Long: "rc group join <machine> asks the RigControl PC of that name on the network to let this PC in;\n" +
			"click Allow there after checking that both PCs show the same code (or run `rc group allow` there),\n" +
			"then confirm here.\n" +
			"rc group join <host[:port]> <code> joins with a code from `rc group pair` instead.",
		Args: UsageArgs(cobra.RangeArgs(1, 2)),
		RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
			if len(args) == 1 {
				return joinByRequest(cmd, opts, n, args[0], forceJoin, yesJoin)
			}
			var res map[string]any
			err := n.local(cmd.Context(), http.MethodPost, "/local/group/join",
				map[string]any{"addr": args[0], "code": cleanCode(args[1]), "force": forceJoin}, &res)
			if err != nil {
				return groupConflict(err, args[0], "this PC holds the CA key of its own group; joining another group discards it. Add --force to join anyway")
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, res)
			}
			fmt.Fprintf(out, "joined the group of %s\n", args[0])
			if w, ok := res["warning"].(string); ok {
				warn(cmd, opts, "warning", w)
			}
			return nil
		}),
	}
	join.Flags().BoolVar(&forceJoin, "force", false, "join even though this PC holds the CA key of its own group")
	join.Flags().BoolVarP(&yesJoin, "yes", "y", false, "with <machine>: confirm as soon as the other PC allows, without asking")

	promote := &cobra.Command{
		Use:   "promote <machine>",
		Short: "Give another machine the group CA key (a second CA holder)",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
			var res map[string]any
			if err := n.local(cmd.Context(), http.MethodPost, "/local/group/promote", map[string]string{"machine": args[0]}, &res); err != nil {
				return mapErr(err, args[0])
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s now holds the group CA key\n", args[0])
			return nil
		}),
	}

	var yesRevoke, rekeyAck bool
	revoke := &cobra.Command{
		Use:   "revoke <machine>",
		Short: "Remove a machine from the group for good",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
			if err := needYes(yesRevoke, "revoking "+args[0]+" cannot be undone"); err != nil {
				return err
			}
			var res map[string]any
			err := n.local(cmd.Context(), http.MethodPost, "/local/group/revoke", map[string]any{"machine": args[0], "rekey_ack": rekeyAck}, &res)
			var pe *peerapi.Error
			if errors.As(err, &pe) && pe.Code == localapi.CodeCAHolder {
				return fail(ExitError, pe.Code, args[0]+" holds a copy of the group CA key (it was promoted), so it can still sign certificates after being revoked. "+
					"The revocation is final only after `rc group rekey` and re-pairing every other machine. Add --rekey-ack to revoke it now and do that next")
			}
			if err != nil {
				return mapErr(err, args[0])
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "revoked %s; the other machines are being told\n", args[0])
			if res["rekey_needed"] == true {
				warn(cmd, opts, "rekey_needed", args[0]+" still has a copy of the group CA key: run `rc group rekey --yes` now and re-pair every other machine to make this final")
			}
			return nil
		}),
	}
	revoke.Flags().BoolVar(&yesRevoke, "yes", false, "confirm")
	revoke.Flags().BoolVar(&rekeyAck, "rekey-ack", false, "revoke a promoted machine (it keeps a CA key copy until you rekey)")

	var yesRekey bool
	rekey := &cobra.Command{
		Use:   "rekey",
		Short: "Replace the group CA; every other machine must re-join",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: run(func(cmd *cobra.Command, n *node, _ []string) error {
			if err := needYes(yesRekey, "rekey replaces the group CA and every other machine must re-join"); err != nil {
				return err
			}
			var res selfWire
			if err := n.local(cmd.Context(), http.MethodPost, "/local/group/rekey", struct{}{}, &res); err != nil {
				return mapErr(err, "")
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), res.Group)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "group CA replaced; the other machines must re-join with `rc group pair` / `rc group join`")
			return nil
		}),
	}
	rekey.Flags().BoolVar(&yesRekey, "yes", false, "confirm")

	status := &cobra.Command{
		Use:   "status",
		Short: "Show this PC's group membership",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: run(func(cmd *cobra.Command, n *node, _ []string) error {
			var s selfWire
			if err := n.local(cmd.Context(), http.MethodGet, "/local/self", nil, &s); err != nil {
				return mapErr(err, "")
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, map[string]any{
					"machine": s.Name, "fingerprint": s.Fingerprint, "version": s.Version, "addr": s.Addr, "addrs": s.Addrs, "group": s.Group,
				})
			}
			addrs := strings.Join(s.Addrs, ", ")
			if addrs == "" {
				addrs = s.Addr
			}
			fmt.Fprintf(out, "machine:     %s\nfingerprint: %s\naddress:     %s\n", s.Name, s.Fingerprint, dash(addrs))
			switch {
			case !s.Group.Member:
				fmt.Fprintln(out, "group:       none (join one with `rc group join <machine>`, or create one with `rc group create`)")
			case s.Group.CAHolder:
				fmt.Fprintf(out, "group:       %s (this PC holds the CA key)\n", s.Group.Name)
			default:
				fmt.Fprintf(out, "group:       %s\n", s.Group.Name)
			}
			fmt.Fprintf(out, "revoked:     %d machine(s), list version %d\n", s.Group.Revoked, s.Group.RevocationVersion)
			return nil
		}),
	}

	cmd.AddCommand(create, pair, join, promote, revoke, rekey, status)
	cmd.AddCommand(newPairRequestCmds(opts, run)...)
	return cmd
}

// joinHints tells the user what to run on the other PC: one join command per
// address this PC can be reached at.
func joinHints(addrs []string, code string) string {
	var b strings.Builder
	switch len(addrs) {
	case 0:
		fmt.Fprintf(&b, "on the other PC run: rc group join <this PC's IP address> %s\n", code)
	case 1:
		fmt.Fprintf(&b, "on the other PC run: rc group join %s %s\n", addrs[0], code)
	default:
		b.WriteString("on the other PC run one of these (use the address on the network you share):\n")
		for _, a := range addrs {
			fmt.Fprintf(&b, "  rc group join %s %s\n", a, code)
		}
	}
	return b.String()
}
