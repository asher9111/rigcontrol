package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/peerapi"
)

// Easy pairing from the command line (spec 7.2): `rc group join <machine>`
// asks a PC found on the network to let this one in; on that PC
// `rc group requests` lists who is asking and `rc group allow|deny` answers.

// pairJoinEvent is one line of /local/pair/join's stream.
type pairJoinEvent struct {
	ID      string     `json:"id,omitempty"`
	Code    string     `json:"code,omitempty"`
	Expires time.Time  `json:"expires,omitzero"`
	Host    string     `json:"host,omitempty"`
	Outcome string     `json:"outcome,omitempty"`
	Group   *groupInfo `json:"group,omitempty"`
	Warning string     `json:"warning,omitempty"`
	Error   *errorBody `json:"error,omitempty"`
	Machine any        `json:"machine,omitempty"`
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

// joinByRequest is `rc group join <machine>`: it asks the PC and waits for
// the owner to click Allow or Deny there.
func joinByRequest(cmd *cobra.Command, opts *Options, n *node, machine string, force bool) error {
	resp, err := n.stream(cmd.Context(), http.MethodPost, "/local/pair/join", map[string]any{"machine": machine, "force": force})
	if err != nil {
		return groupConflict(err, machine, "this PC holds the CA key of its own group; joining another group discards it. Add --force to join anyway")
	}
	defer resp.Body.Close()
	out := cmd.OutOrStdout()
	host := machine
	dec := json.NewDecoder(resp.Body)
	for {
		var ev pairJoinEvent
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return fail(ExitError, "error", "the RigControl service stopped answering before "+host+" decided")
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
		switch ev.Outcome {
		case "":
			if !opts.JSON {
				fmt.Fprintf(out, "Asking %s … code %s — click Allow there (waiting up to 10 minutes)…\n", host, ev.Code)
			}
			continue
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
			return fail(ExitError, "expired", "nobody clicked Allow on "+host+" within 10 minutes; run the command again")
		case "replaced":
			return fail(ExitError, "replaced", "a newer request from this PC to "+host+" replaced this one")
		}
		if ev.Error != nil {
			return mapErr(&peerapi.Error{Status: http.StatusBadGateway, Code: ev.Error.Code, Message: ev.Error.Message}, host)
		}
		return fail(ExitError, "error", "unexpected answer "+ev.Outcome+" from the RigControl service")
	}
}

type pairRequestRow struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	IP          string    `json:"ip"`
	Code        string    `json:"code"`
	Expires     time.Time `json:"expires"`
}

func newPairRequestCmds(opts *Options, run func(f func(cmd *cobra.Command, n *node, args []string) error) func(*cobra.Command, []string) error) []*cobra.Command {
	requests := &cobra.Command{
		Use:   "requests",
		Short: "List the PCs asking to join through this PC",
		Args:  UsageArgs(cobra.NoArgs),
		RunE: run(func(cmd *cobra.Command, n *node, _ []string) error {
			rows := []pairRequestRow{}
			if err := n.local(cmd.Context(), http.MethodGet, "/local/pair/requests", nil, &rows); err != nil {
				return mapErr(err, "")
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
				cells = append(cells, []string{r.Name, r.IP, r.Code, localTime(r.Expires), r.ID})
			}
			printTable(out, []string{"NAME", "IP", "CODE", "EXPIRES", "ID"}, cells)
			fmt.Fprintln(out, "check that the PC asking shows the same code, then run `rc group allow <name>` (or `rc group deny <name>`)")
			return nil
		}),
	}
	decide := func(verb string) *cobra.Command {
		return &cobra.Command{
			Use:   verb + " <name|id>",
			Short: map[string]string{"allow": "Let a PC that asked to join into the group", "deny": "Refuse a PC that asked to join"}[verb],
			Args:  UsageArgs(cobra.ExactArgs(1)),
			RunE: run(func(cmd *cobra.Command, n *node, args []string) error {
				var res struct {
					Name         string    `json:"name"`
					GroupCreated bool      `json:"group_created"`
					Group        groupInfo `json:"group"`
				}
				var raw map[string]any
				path := "/local/pair/requests/" + url.PathEscape(args[0]) + "/" + verb
				if err := n.local(cmd.Context(), http.MethodPost, path, struct{}{}, &raw); err != nil {
					return mapErr(err, "")
				}
				out := cmd.OutOrStdout()
				if opts.JSON {
					return printJSON(out, raw)
				}
				b, _ := json.Marshal(raw)
				_ = json.Unmarshal(b, &res)
				if verb == "deny" {
					fmt.Fprintf(out, "denied %s\n", res.Name)
					return nil
				}
				if res.GroupCreated {
					fmt.Fprintf(out, "created group %q; this PC holds the group CA key\n", res.Group.Name)
				}
				fmt.Fprintf(out, "%s joined the group\n", res.Name)
				return nil
			}),
		}
	}
	return []*cobra.Command{requests, decide("allow"), decide("deny")}
}
