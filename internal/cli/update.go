package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/update"
)

func init() { Register(newUpdateCmd) }

// How `rc update` waits for a machine to come back with the pushed exe.
var (
	updatePoll = 2 * time.Second
	updateWait = 150 * time.Second // a slow success takes about 124 s
)

const (
	versionTimeout = 15 * time.Second // the version check before sending
	uploadTimeout  = 10 * time.Minute // sending rc.exe
	pollTimeout    = 5 * time.Second  // each version poll
)

// updateRow is one machine's outcome, as printed by `rc update --json`.
type updateRow struct {
	Machine string `json:"machine"`
	Result  string `json:"result"` // updated | up_to_date | failed
	Error   string `json:"error"`
}

// pushed is the exe `rc update` sends.
type pushed struct {
	path, sha, version string
	size               int64
}

func newUpdateCmd(opts *Options) *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "update <machine> | --all",
		Short: "Install this rc.exe on a machine (or all) and restart its service",
		Long: `Send this rc.exe to a machine (or to every online machine in your group, this
PC last) and restart its RigControl service with it. The machine checks the
file's SHA-256, swaps it in and restarts; if the new version does not come up
and answer within 60 seconds it puts the old one back by itself. A machine
already running this exact build is reported "up to date" and left alone.
Each machine is reported as "updated", "up to date" or "failed: <reason>".`,
		Example: "  rc update rig\n  rc update --all",
		Args:    UsageArgs(cobra.MaximumNArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			if all == (len(args) == 1) {
				return usageFail("name one machine or use --all")
			}
			ctx := cmd.Context()
			exe, err := ownExe()
			if err != nil {
				return err
			}
			var names []string
			if all {
				if names, err = updateTargets(cmd, opts, n); err != nil {
					return err
				}
			} else {
				m, err := machineArg(args[0])
				if err != nil {
					return err
				}
				names = []string{m}
			}

			out := cmd.OutOrStdout()
			progress := cmd.ErrOrStderr()
			if opts.JSON {
				progress = io.Discard
			}
			rows := make([]updateRow, 0, len(names))
			reached, failed := 0, 0
			for _, m := range names {
				row, ok := updateMachine(ctx, n, m, exe, progress)
				rows = append(rows, row)
				if ok {
					reached++
				}
				if row.Result == "failed" {
					failed++
				}
				if !opts.JSON {
					switch row.Result {
					case "updated":
						fmt.Fprintf(out, "%s: updated\n", m)
					case "up_to_date":
						fmt.Fprintf(out, "%s: up to date\n", m)
					default:
						fmt.Fprintf(out, "%s: failed: %s\n", m, row.Error)
					}
				}
			}
			if opts.JSON {
				if err := printJSON(out, rows); err != nil {
					return err
				}
			}
			switch {
			case reached == 0:
				return ExitWith(ExitUnreachable)
			case failed > 0:
				return ExitWith(ExitPartial)
			}
			return nil
		}),
	}
	cmd.Flags().BoolVar(&all, "all", false, "update every online machine in your group (this PC last)")
	return cmd
}

// ownExe is this rc.exe with its hash and version.
func ownExe() (pushed, error) {
	path, err := selfExe()
	if err != nil {
		return pushed{}, fmt.Errorf("find this rc.exe: %w", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return pushed{}, err
	}
	if fi.Size() > update.MaxSize {
		return pushed{}, fmt.Errorf("%s is larger than %d MB", path, update.MaxSize>>20)
	}
	sha, err := update.HashFile(path)
	if err != nil {
		return pushed{}, err
	}
	return pushed{path: path, sha: sha, version: headerVersion(peerapi.Version), size: fi.Size()}, nil
}

// headerVersion makes v fit the X-RC-Version header's token syntax.
func headerVersion(v string) string {
	b := []byte(v)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._+-", c) >= 0) {
			b[i] = '_'
		}
	}
	switch {
	case len(b) == 0:
		return "unknown"
	case len(b) > 64:
		b = b[:64]
	}
	return string(b)
}

// updateTargets lists the online group members, this PC last (its node
// relays the others' updates, and restarts with its own). Offline members
// are reported and skipped.
func updateTargets(cmd *cobra.Command, opts *Options, n *node) ([]string, error) {
	var ms []machineWire
	if err := n.local(cmd.Context(), http.MethodGet, "/local/machines", nil, &ms); err != nil {
		return nil, mapErr(err, "")
	}
	var names []string
	self := ""
	for _, m := range ms {
		switch {
		case !m.Member:
		case !m.Online:
			warn(cmd, opts, "offline", m.Name+" is offline; not updated")
		case m.Self:
			self = m.Name
		default:
			names = append(names, m.Name)
		}
	}
	if self != "" {
		names = append(names, self)
	}
	if len(names) == 0 {
		return nil, fail(ExitUnreachable, "unreachable", "no machine in your group is online")
	}
	return names, nil
}

// updateMachine pushes exe to machine m and waits for it to come back running
// it. reached reports whether m answered at all.
func updateMachine(ctx context.Context, n *node, m string, exe pushed, progress io.Writer) (row updateRow, reached bool) {
	row = updateRow{Machine: m, Result: "failed"}
	c := n.client(m)
	failWith := func(err error) (updateRow, bool) {
		err = updateErr(err, m)
		row.Error = err.Error()
		return row, exitCodeFor(err) != ExitUnreachable
	}

	vctx, cancel := context.WithTimeout(ctx, versionTimeout)
	v, err := c.Version(vctx)
	cancel()
	if err != nil {
		return failWith(err)
	}
	if v.Updating {
		return failWith(update.ErrInProgress)
	}
	if strings.EqualFold(v.ExeSHA256, exe.sha) {
		row.Result = "up_to_date"
		return row, true
	}
	oldSHA := v.ExeSHA256

	f, err := os.Open(exe.path)
	if err != nil {
		row.Error = err.Error()
		return row, true
	}
	fmt.Fprintf(progress, "%s: sending rc.exe (%s)\n", m, humanSize(uint64(exe.size)))
	uctx, cancel := context.WithTimeout(ctx, uploadTimeout)
	upToDate, err := c.Update(uctx, f, exe.size, exe.sha, exe.version)
	cancel()
	f.Close()
	if err != nil {
		return failWith(err)
	}
	if upToDate {
		row.Result = "up_to_date"
		return row, true
	}

	// The machine restarts its service with the new exe now. It is updated
	// once it runs the new exe and its helper no longer holds the update
	// lock (until then it may still roll back).
	fmt.Fprintf(progress, "%s: restarting with the new version\n", m)
	deadline := time.Now().Add(updateWait)
	stillUpdating := false // what the last poll said
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			row.Error = "interrupted while " + m + " restarts; check `rc machines` for its version"
			return row, true
		case <-time.After(updatePoll):
		}
		pctx, cancel := context.WithTimeout(ctx, pollTimeout)
		v, err := c.Version(pctx)
		cancel()
		if err != nil {
			stillUpdating = false // restarting, or gone
			continue
		}
		stillUpdating = v.Updating
		switch {
		case v.Updating:
		case strings.EqualFold(v.ExeSHA256, exe.sha):
			row.Result = "updated"
			return row, true
		case strings.EqualFold(v.ExeSHA256, oldSHA):
			// The helper is done and the previous exe runs again.
			row.Error = "the new version didn't come up; rolled back to the previous version (see update.log on " + m + ")"
			return row, true
		}
	}
	if stillUpdating {
		row.Error = fmt.Sprintf("still updating after %g s — check update.log on %s", updateWait.Seconds(), m)
	} else {
		row.Error = "did not come back with the new version (it rolls back automatically — check update.log on " + m + ")"
	}
	return row, true
}

// updateErr explains an update failure on m.
func updateErr(err error, m string) error {
	switch {
	case errors.Is(err, update.ErrNotService):
		return fail(ExitError, peerapi.CodeNotService, m+" is not running as the installed RigControl service — run `rc service install` there first")
	case errors.Is(err, update.ErrInProgress):
		return fail(ExitError, peerapi.CodeUpdateInProgress, "an update is already in progress on "+m+"; try again in a few minutes")
	case errors.Is(err, update.ErrShaMismatch):
		return fail(ExitError, peerapi.CodeShaMismatch, "the file arrived damaged (SHA-256 mismatch); try again")
	}
	var pe *peerapi.Error
	if errors.As(err, &pe) && pe.Status == http.StatusNotFound && pe.Code == peerapi.CodeInternal {
		// The route itself is missing (a plain 404, not a JSON error).
		return fail(ExitError, "update_unsupported", m+" runs an rc without remote update — install this build there once with `rc service install`")
	}
	return mapErr(err, m)
}
