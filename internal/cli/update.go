package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	// Viewer is how the rc-viewer.exe next to this rc.exe fared: updated |
	// up_to_date | failed; "" when none was sent (no viewer here, or rc.exe
	// failed).
	Viewer      string `json:"viewer,omitempty"`
	ViewerInUse bool   `json:"viewer_in_use,omitempty"` // open viewer windows keep the old one until reopened
	ViewerError string `json:"viewer_error,omitempty"`
}

// line is the row as `rc update` prints it.
func (r updateRow) line() string {
	var s string
	switch r.Result {
	case "updated":
		s = r.Machine + ": updated"
	case "up_to_date":
		s = r.Machine + ": up to date"
	default:
		return r.Machine + ": failed: " + r.Error
	}
	switch {
	case r.Viewer == "updated" && r.ViewerInUse:
		s += ", viewer updated (open viewer windows use it once reopened)"
	case r.Viewer == "updated":
		s += ", viewer updated"
	case r.Viewer == "up_to_date":
		s += ", viewer up to date"
	case r.Viewer == "failed":
		s += ", viewer failed: " + r.ViewerError
	}
	return s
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
Each machine is reported as "updated", "up to date" or "failed: <reason>".

The rc-viewer.exe next to this rc.exe goes along (after rc.exe): the machine
puts it in place of its viewer. Viewer windows open there keep running the
old one until they are closed and opened again.`,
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
			viewer, hasViewer, err := ownViewer(exe.path)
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
				if hasViewer && row.Result != "failed" {
					updateViewerOn(ctx, n, m, viewer, progress, &row)
				}
				rows = append(rows, row)
				if ok {
					reached++
				}
				if row.Result == "failed" || row.Viewer == "failed" {
					failed++
				}
				if !opts.JSON {
					fmt.Fprintln(out, row.line())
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

// ownViewer is the rc-viewer.exe next to rc.exe at exePath, with its hash;
// ok is false when there is none.
func ownViewer(exePath string) (v pushed, ok bool, err error) {
	path := filepath.Join(filepath.Dir(exePath), update.ViewerExe)
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return pushed{}, false, nil
	}
	if err != nil {
		return pushed{}, false, err
	}
	if fi.Size() > update.MaxSize {
		return pushed{}, false, fmt.Errorf("%s is larger than %d MB", path, update.MaxSize>>20)
	}
	sha, err := update.HashFile(path)
	if err != nil {
		return pushed{}, false, err
	}
	return pushed{path: path, sha: sha, size: fi.Size()}, true, nil
}

// updateViewerOn sends viewer to machine m (which already runs this rc.exe)
// and records the outcome in row.
func updateViewerOn(ctx context.Context, n *node, m string, viewer pushed, progress io.Writer, row *updateRow) {
	failWith := func(msg string) { row.Viewer, row.ViewerError = "failed", msg }
	f, err := os.Open(viewer.path)
	if err != nil {
		failWith(err.Error())
		return
	}
	defer f.Close()
	fmt.Fprintf(progress, "%s: sending rc-viewer.exe (%s)\n", m, humanSize(uint64(viewer.size)))
	uctx, cancel := context.WithTimeout(ctx, uploadTimeout)
	res, err := n.client(m).UpdateViewer(uctx, f, viewer.size, viewer.sha)
	cancel()
	switch {
	case errors.Is(err, peerapi.ErrViewerUnsupported):
		failWith(m + " runs a RigControl that can't take a viewer update; run `rc update " + m + "` again")
	case err != nil:
		failWith(updateErr(err, m).Error())
	case res.UpToDate:
		row.Viewer = "up_to_date"
	default:
		row.Viewer, row.ViewerInUse = "updated", res.InUse
	}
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
