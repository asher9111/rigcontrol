package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
)

// Easy pairing from the command line (spec 7.2), confirmed on both PCs:
// `rc group join <machine>` asks a PC found on the network to let this one in;
// on that PC `rc group requests` lists who is asking and
// `rc group allow <name>` (after comparing the code) or `rc group deny`
// answers; back on the new PC the join is confirmed.

// pairJoinEvent is one line of /local/pair/join's stream.
type pairJoinEvent struct {
	Phase           string     `json:"phase,omitempty"`
	ID              string     `json:"id,omitempty"`
	Code            string     `json:"code,omitempty"`
	Host            string     `json:"host,omitempty"`
	HostFingerprint string     `json:"host_fingerprint,omitempty"`
	Expires         time.Time  `json:"expires,omitzero"`
	Outcome         string     `json:"outcome,omitempty"`
	Group           *groupInfo `json:"group,omitempty"`
	Warning         string     `json:"warning,omitempty"`
	Error           *errorBody `json:"error,omitempty"`
	Machine         any        `json:"machine,omitempty"`
}

// stream sends in to a /local route and returns the open response of a
// streamed (2xx) reply; error replies become *peerapi.Error.
func (n *node) stream(ctx context.Context, method, path string, in any) (*http.Response, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://local"+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, peerapi.ResponseError(resp)
	}
	return resp, nil
}

// askYes asks a yes/no question on stdin; anything but y/yes (or no input)
// is no.
func askYes(cmd *cobra.Command, in *bufio.Reader, question string) bool {
	fmt.Fprint(cmd.OutOrStdout(), question+" [y/N] ")
	line, _ := in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// joinByRequest is `rc group join <machine>`: it asks the PC, waits for the
// owner to click Allow there, then confirms here (asking, unless yes).
func joinByRequest(cmd *cobra.Command, opts *Options, n *node, machine string, force, yes bool) error {
	if opts.JSON && !yes {
		return usageFail("rc group join <machine> --json cannot ask whether to join; add --yes")
	}
	resp, err := n.stream(cmd.Context(), http.MethodPost, "/local/pair/join", map[string]any{"machine": machine, "force": force})
	if err != nil {
		var pe *peerapi.Error
		if errors.As(err, &pe) && pe.Code == localapi.CodeAlreadyInGroup {
			return fail(ExitError, pe.Code, "this PC is already in a group; joining "+machine+"'s group leaves it. Add --force to join anyway")
		}
		return groupConflict(err, machine, "this PC holds the CA key of its own group; joining another group discards it. Add --force to join anyway")
	}
	defer resp.Body.Close()
	out := cmd.OutOrStdout()
	stdin := bufio.NewReader(cmd.InOrStdin())
	host, id := machine, ""
	dec := json.NewDecoder(resp.Body)
	for {
		var ev pairJoinEvent
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return fail(ExitError, "error", "the RigControl service stopped answering before the join finished")
			}
			return mapErr(err, host)
		}
		if ev.Host != "" {
			host = ev.Host
		}
		if opts.JSON {
			if err := printJSON(out, ev); err != nil {
				return err
			}
		}
		switch {
		case ev.Phase == "code":
			id = ev.ID
			if !opts.JSON {
				fmt.Fprintf(out, "Asking %s … code %s — click Allow there (waiting up to 10 minutes)…\n", host, ev.Code)
			}
			continue
		case ev.Phase == "approved":
			ok := yes
			if !ok {
				ok = askYes(cmd, stdin, host+" allowed this PC. Join its group?")
			}
			verb := "decline"
			if ok {
				verb = "confirm"
			}
			if err := n.local(cmd.Context(), http.MethodPost, "/local/pair/join/"+url.PathEscape(id)+"/"+verb, struct{}{}, nil); err != nil {
				return mapErr(err, host)
			}
			continue
		}
		switch ev.Outcome {
		case "allowed":
			if !opts.JSON {
				fmt.Fprintf(out, "joined the group of %s\n", host)
			}
			if ev.Warning != "" {
				warn(cmd, opts, "warning", ev.Warning)
			}
			return nil
		case "denied":
			return fail(ExitError, "denied", host+" denied the request")
		case "expired":
			return fail(ExitError, "expired", "the join was not finished within 10 minutes; run the command again")
		case "replaced":
			return fail(ExitError, "replaced", "a newer request from this PC to "+host+" replaced this one")
		case "declined":
			return fail(ExitError, "declined", "not joined: the join was declined on this PC")
		}
		if ev.Error != nil {
			return mapErr(&peerapi.Error{Status: http.StatusBadGateway, Code: ev.Error.Code, Message: ev.Error.Message}, host)
		}
		return fail(ExitError, "error", "unexpected answer from the RigControl service")
	}
}

type pairRequestRow struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	IP          string    `json:"ip"`
	Code        string    `json:"code"`
	Expires     time.Time `json:"expires"`
	State       string    `json:"state"`
}

// findRequest picks the pending request named key (id, fingerprint, or the
// only one with that name), as the node does.
func findRequest(rows []pairRequestRow, key string) (pairRequestRow, error) {
	var byName []pairRequestRow
	for _, r := range rows {
		if r.ID == key || r.Fingerprint == key {
			return r, nil
		}
		if strings.EqualFold(r.Name, key) {
			byName = append(byName, r)
		}
	}
	switch len(byName) {
	case 0:
		return pairRequestRow{}, fail(ExitError, "not_found", "no join request from "+key+" is waiting — run `rc group requests`")
	case 1:
		return byName[0], nil
	}
	return pairRequestRow{}, fail(ExitError, "ambiguous", "several waiting join requests come from PCs named "+key+"; use the ID from `rc group requests`")
}

func newPairRequestCmds(opts *Options, run func(f func(cmd *cobra.Command, n *node, args []string) error) func(*cobra.Command, []string) error) []*cobra.Command {
	list := func(cmd *cobra.Command, n *node) ([]pairRequestRow, error) {
		rows := []pairRequestRow{}
		err := n.local(cmd.Context(), http.MethodGet, "/local/pair/requests", nil, &rows)
		return rows, mapErr(err, "")
	}
	requests := &cobra.Command{
		Use:   "requests",
		Short: "List the PCs asking to join through this PC",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: run(func(cmd *cobra.Command, n *node, _ []string) error {
			rows, err := list(cmd, n)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, rows)
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, "no PC is asking to join")
				return nil
			}
			var cells [][]string
			for _, r := range rows {
				cells = append(cells, []string{r.Name, r.IP, r.Code, r.State, localTime(r.Expires), r.ID})
			}
			printTable(out, []string{"NAME", "IP", "CODE", "STATE", "EXPIRES", "ID"}, cells)
			fmt.Fprintln(out, "check that the PC asking shows the same code, then run `rc group allow <name>` (or `rc group deny <name>`)")
			return nil
		}),
	}

	var code string
	allow := &cobra.Command{
		Use:   "allow <name|id>",
		Short: "Let a PC that asked to join into the group (after comparing the code)",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
			rows, err := list(cmd, n)
			if err != nil {
				return err
			}
			r, err := findRequest(rows, args[0])
			if err != nil {
				return err
			}
			if code == "" {
				if !askYes(cmd, bufio.NewReader(cmd.InOrStdin()), fmt.Sprintf("Allow %s (%s) with code %s?", r.Name, r.IP, r.Code)) {
					return fail(ExitError, "cancelled", "not allowed (to allow without asking, pass --code with the code the other PC shows)")
				}
				code = r.Code
			}
			var res struct {
				Name string `json:"name"`
			}
			var raw map[string]any
			path := "/local/pair/requests/" + url.PathEscape(r.ID) + "/allow"
			if err := n.local(cmd.Context(), http.MethodPost, path, map[string]string{"code": code, "fingerprint": r.Fingerprint}, &raw); err != nil {
				return mapErr(err, "")
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, raw)
			}
			b, _ := json.Marshal(raw)
			_ = json.Unmarshal(b, &res)
			fmt.Fprintf(out, "allowed %s; it joins once it is confirmed on %s\n", res.Name, res.Name)
			return nil
		}),
	}
	allow.Flags().StringVar(&code, "code", "", "the code the other PC shows (allows without asking)")

	deny := &cobra.Command{
		Use:   "deny <name|id>",
		Short: "Refuse a PC that asked to join",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
			var raw map[string]any
			path := "/local/pair/requests/" + url.PathEscape(args[0]) + "/deny"
			if err := n.local(cmd.Context(), http.MethodPost, path, struct{}{}, &raw); err != nil {
				return mapErr(err, "")
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), raw)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "denied %v\n", raw["name"])
			return nil
		}),
	}
	return []*cobra.Command{requests, allow, deny}
}
