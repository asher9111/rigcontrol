package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/transfer"
)

func init() {
	Register(newJobsCmd)
	Register(newWaitCmd)
	Register(newOutputCmd)
	Register(newCancelCmd)
}

// followHook, when set (tests), runs after the first record of a followed job
// with the cancel func of the follow context: it simulates Ctrl+C.
var followHook func(cancel context.CancelFunc)

// jobRef names a job as machine/id.
type jobRef struct{ machine, id string }

func (r jobRef) String() string { return r.machine + "/" + r.id }

var jobIDRe = regexp.MustCompile(`^[A-Za-z0-9]+$`)

func parseRef(s string) (jobRef, error) {
	m, id, ok := strings.Cut(s, "/")
	if !ok || !rpath.ValidName(m) || !jobIDRe.MatchString(id) {
		return jobRef{}, usageFail(fmt.Sprintf("invalid job %q (expected machine/id, as printed when the job started)", s))
	}
	return jobRef{strings.ToLower(m), id}, nil
}

func refOf(machine string, j *jobs.Job) jobRef {
	if j.Machine != "" {
		machine = j.Machine
	}
	return jobRef{machine, j.ID}
}

func terminalState(s string) bool {
	switch s {
	case jobs.StateDone, jobs.StateFailed, jobs.StateCancelled, jobs.StateInterrupted:
		return true
	}
	return false
}

// startedJob handles a freshly submitted job: with detach it prints the
// reference and returns; otherwise it follows the job to its end.
func startedJob(cmd *cobra.Command, opts *Options, n *node, machine string, j *jobs.Job, detach bool) error {
	ref := refOf(machine, j)
	out := cmd.OutOrStdout()
	if detach {
		if opts.JSON {
			return writeLine(out, map[string]any{"job": j})
		}
		fmt.Fprintln(out, ref)
		return nil
	}
	if opts.JSON {
		if err := writeLine(out, map[string]any{"ref": ref.String()}); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(cmd.ErrOrStderr(), "job: "+ref.String())
	}
	return followJob(cmd, opts, n, ref, j.Spec.Kind)
}

func writeLine(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }

// interruptContext is cancelled by Ctrl+C.
func interruptContext(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	return signal.NotifyContext(parent, os.Interrupt)
}

// detached reports that the job keeps running on its machine.
func detached(cmd *cobra.Command, opts *Options, ref jobRef) error {
	if opts.JSON {
		return writeLine(cmd.OutOrStdout(), map[string]string{"detached": ref.String()})
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "detached: %s still running — rc wait %s\n", ref, ref)
	return nil
}

// lostTrack reports that the connection to the job's machine failed while
// following it, so the outcome is not known here: the job is left alone and
// the exit status is 3. running says the job was seen still running.
func lostTrack(cmd *cobra.Command, opts *Options, ref jobRef, running bool) error {
	state, text := "unknown", "state unknown (lost connection to "+ref.machine+")"
	if running {
		state, text = "running", "still running"
	}
	if opts.JSON {
		if err := writeLine(cmd.OutOrStdout(), map[string]string{"detached": ref.String(), "state": state}); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(cmd.ErrOrStderr(), "detached: %s %s — rc wait %s\n", ref, text, ref)
	}
	return ExitWith(ExitUnreachable)
}

// followJob streams the job's output until it finishes, then reports the
// result and exits with the job's exit code. Ctrl+C or a lost connection
// detaches instead: the job keeps running.
func followJob(cmd *cobra.Command, opts *Options, n *node, ref jobRef, kind string) error {
	ctx, stop := interruptContext(cmd)
	defer stop()
	c := n.client(ref.machine)
	body, err := c.JobOutput(ctx, ref.id, true)
	if err != nil {
		var pe *peerapi.Error
		if ctx.Err() != nil {
			return detached(cmd, opts, ref)
		}
		if !errors.As(err, &pe) {
			return lostTrack(cmd, opts, ref, false)
		}
		return mapErr(err, ref.machine)
	}
	r := newRecordPrinter(cmd, opts, kind == jobs.KindPull)
	br := bufio.NewReader(body)
	first := true
	for ctx.Err() == nil {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			r.print(line)
			if first && followHook != nil {
				followHook(stop)
			}
			first = false
		}
		if err != nil {
			break
		}
	}
	body.Close()
	r.clear()
	if ctx.Err() != nil {
		return detached(cmd, opts, ref)
	}
	j, err := c.Job(ctx, ref.id)
	if ctx.Err() != nil {
		return detached(cmd, opts, ref)
	}
	if err != nil {
		return lostTrack(cmd, opts, ref, false)
	}
	if !terminalState(j.State) {
		// The stream ended without the job finishing: the connection dropped.
		return lostTrack(cmd, opts, ref, true)
	}
	return finishJob(cmd, opts, ref, j, true)
}

// finishJob prints the outcome of a finished job and returns its exit status.
// compact keeps the JSON form on one line (for streams of JSON lines).
func finishJob(cmd *cobra.Command, opts *Options, ref jobRef, j *jobs.Job, compact bool) error {
	if opts.JSON {
		var err error
		if compact {
			err = writeLine(cmd.OutOrStdout(), map[string]any{"job": j})
		} else {
			err = printJSON(cmd.OutOrStdout(), map[string]any{"job": j})
		}
		if err != nil {
			return err
		}
	} else if j.Spec.Kind == jobs.KindPull {
		printPullSummary(cmd, j)
	}
	return jobExit(ref, j)
}

// jobExit maps a finished job to the process exit status: the job's own exit
// code (the remote command's for exec; 0, 3 or 4 for a transfer), and 1 when
// there is none (the command never started), it is negative, or the job was
// cancelled or interrupted.
func jobExit(ref jobRef, j *jobs.Job) error {
	code := ExitError
	if j.ExitCode != nil && *j.ExitCode >= 0 {
		code = *j.ExitCode
	}
	switch j.State {
	case jobs.StateCancelled:
		return fail(ExitError, "cancelled", "job "+ref.String()+" was cancelled")
	case jobs.StateInterrupted:
		return fail(ExitError, "interrupted", "job "+ref.String()+" was interrupted by a node restart")
	case jobs.StateFailed:
		if code == 0 {
			code = ExitError
		}
	}
	if code == 0 {
		return nil
	}
	if j.State == jobs.StateDone || (j.Spec.Kind == jobs.KindPull && code == ExitPartial) {
		return ExitWith(code) // the command's own code, or a summary already shown
	}
	if strings.HasPrefix(j.Error, "no_user_session:") {
		return fail(ExitError, "no_user_session", "nobody is logged in on "+ref.machine+" — log in there, or use --as system for console programs")
	}
	msg := j.Error
	if msg == "" {
		msg = "job " + ref.String() + " failed"
	}
	return fail(code, "job_failed", msg)
}

func printPullSummary(cmd *cobra.Command, j *jobs.Job) {
	if len(j.Summary) == 0 {
		return
	}
	var s transfer.Summary
	if json.Unmarshal(j.Summary, &s) != nil {
		return
	}
	fmt.Fprintf(cmd.OutOrStdout(), "copied %d %s (%s), skipped %d\n", s.Copied, plural(s.Copied, "file", "files"), humanSize(uint64(max(s.Bytes, 0))), s.Skipped)
	e := cmd.ErrOrStderr()
	for _, f := range s.Failed {
		fmt.Fprintf(e, "failed: %s: %s\n", f.Path, f.Err)
	}
	for _, p := range s.Locked {
		fmt.Fprintf(e, "locked: %s (in use by another program)\n", p)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// record is one line of a job's output.jsonl.
// stdout/stderr bytes are in Data (UTF-8 text) or DataB64 (any other bytes,
// e.g. an OEM code page, base64).
type record struct {
	T       string          `json:"t"`
	Stream  string          `json:"stream"`
	Data    *string         `json:"data,omitempty"`
	DataB64 string          `json:"data_b64,omitempty"`
	Event   json.RawMessage `json:"event,omitempty"`
}

// recordPrinter shows job output records: raw JSON lines under --json,
// otherwise stdout/stderr passthrough and, for pulls on a terminal, one
// updating progress line on stderr.
type recordPrinter struct {
	cmd      *cobra.Command
	opts     *Options
	progress bool
	shown    int // width of the progress line on screen
}

func newRecordPrinter(cmd *cobra.Command, opts *Options, pull bool) *recordPrinter {
	return &recordPrinter{cmd: cmd, opts: opts, progress: pull && !opts.JSON && isTerminal(cmd.ErrOrStderr())}
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func (p *recordPrinter) print(line []byte) {
	if p.opts.JSON {
		p.cmd.OutOrStdout().Write(line)
		return
	}
	var rec record
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	switch rec.Stream {
	case "stdout", "stderr":
		var b []byte
		switch {
		case rec.Data != nil:
			b = []byte(*rec.Data)
		case rec.DataB64 != "":
			var err error
			if b, err = base64.StdEncoding.DecodeString(rec.DataB64); err != nil {
				return
			}
		default:
			return
		}
		p.clear()
		w := p.cmd.OutOrStdout()
		if rec.Stream == "stderr" {
			w = p.cmd.ErrOrStderr()
		}
		w.Write(b) // raw bytes: the terminal decodes them as the program meant
	case "event":
		if !p.progress {
			return
		}
		var ev transfer.Event
		if json.Unmarshal(rec.Event, &ev) == nil && ev.FilesTotal > 0 {
			p.update(ev)
		}
	}
}

func (p *recordPrinter) update(ev transfer.Event) {
	s := fmt.Sprintf("%d/%d files  %s / %s", ev.FilesDone, ev.FilesTotal, humanSize(uint64(max(ev.BytesDone, 0))), humanSize(uint64(max(ev.BytesTotal, 0))))
	if ev.RateBps > 0 {
		s += "  " + humanSize(uint64(ev.RateBps)) + "/s"
		if left := ev.BytesTotal - ev.BytesDone; left > 0 {
			s += "  ETA " + (time.Duration(left/ev.RateBps) * time.Second).String()
		}
	}
	pad := ""
	if p.shown > len(s) {
		pad = strings.Repeat(" ", p.shown-len(s))
	}
	fmt.Fprint(p.cmd.ErrOrStderr(), "\r"+s+pad)
	p.shown = len(s)
}

// clear ends the progress line so other output starts on a fresh line.
func (p *recordPrinter) clear() {
	if p.shown > 0 {
		fmt.Fprint(p.cmd.ErrOrStderr(), "\r"+strings.Repeat(" ", p.shown)+"\r")
		p.shown = 0
	}
}

func newJobsCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "jobs [machine]",
		Short: "List jobs on a machine (default this PC)",
		Args:  UsageArgs(cobra.MaximumNArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ctx := cmd.Context()
			var machine string
			if len(args) == 1 {
				machine = strings.ToLower(args[0])
			} else {
				var err error
				if machine, err = n.selfName(ctx); err != nil {
					return err
				}
			}
			js, err := n.client(machine).Jobs(ctx)
			if err != nil {
				return mapErr(err, machine)
			}
			if js == nil {
				js = []*jobs.Job{}
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, js)
			}
			rows := make([][]string, 0, len(js))
			for _, j := range js {
				exit := "-"
				if j.ExitCode != nil {
					exit = fmt.Sprint(*j.ExitCode)
				}
				rows = append(rows, []string{refOf(machine, j).String(), j.Spec.Kind, j.State, exit, localTime(j.Created), describeJob(j)})
			}
			printTable(out, []string{"JOB", "KIND", "STATE", "EXIT", "CREATED", "WHAT"}, rows)
			return nil
		}),
	}
}

func describeJob(j *jobs.Job) string {
	switch {
	case j.Spec.Pull != nil:
		p := j.Spec.Pull
		return p.SourceMachine + ":" + p.SourcePath + " -> " + p.DestPath
	case j.Spec.Exec != nil:
		return strings.Join(j.Spec.Exec.Argv, " ")
	}
	return ""
}

func newWaitCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "wait <machine/id>",
		Short: "Wait for a job to finish and exit with its result",
		Long: `Wait for a job to finish. The exit code is the job's: a command's own exit
code for exec, 0 / 3 (machine unreachable) / 4 (some files not copied) for a
transfer. Ctrl+C stops waiting; the job keeps running.`,
		Args: UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ref, err := parseRef(args[0])
			if err != nil {
				return err
			}
			ctx, stop := interruptContext(cmd)
			defer stop()
			j, err := n.client(ref.machine).WaitJob(ctx, ref.id)
			if err != nil {
				if ctx.Err() != nil {
					return detached(cmd, opts, ref)
				}
				return mapErr(err, ref.machine)
			}
			if !terminalState(j.State) {
				// The node shut down while we waited: it answered with the
				// job still running (it resumes after a restart).
				if opts.JSON {
					writeLine(cmd.OutOrStdout(), map[string]string{"detached": ref.String(), "state": "running"})
					return ExitWith(ExitUnreachable)
				}
				return fail(ExitUnreachable, localapi.CodeUnreachable, fmt.Sprintf("%s is still running but %s stopped answering — run rc wait %s again", ref, ref.machine, ref))
			}
			return finishJob(cmd, opts, refOf(ref.machine, j), j, false)
		}),
	}
}

func newOutputCmd(opts *Options) *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "output <machine/id>",
		Short: "Show what a job printed",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ref, err := parseRef(args[0])
			if err != nil {
				return err
			}
			ctx, stop := interruptContext(cmd)
			defer stop()
			body, err := n.client(ref.machine).JobOutput(ctx, ref.id, follow)
			if err != nil {
				return mapErr(err, ref.machine)
			}
			defer body.Close()
			r := newRecordPrinter(cmd, opts, false)
			br := bufio.NewReader(body)
			for {
				line, err := br.ReadBytes('\n')
				if len(line) > 0 && line[len(line)-1] == '\n' {
					r.print(line)
				}
				if err == io.EOF || ctx.Err() != nil {
					return nil // finished, or Ctrl+C: the job is unaffected
				}
				if err != nil {
					return mapErr(err, ref.machine)
				}
			}
		}),
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep showing output until the job finishes")
	return cmd
}

func newCancelCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <machine/id>",
		Short: "Stop a running job",
		Args:  UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			ref, err := parseRef(args[0])
			if err != nil {
				return err
			}
			j, err := n.client(ref.machine).CancelJob(cmd.Context(), ref.id)
			if err != nil {
				return mapErr(err, ref.machine)
			}
			if opts.JSON {
				return printJSON(cmd.OutOrStdout(), map[string]any{"job": j})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "cancelling %s (%s)\n", refOf(ref.machine, j), j.State)
			return nil
		}),
	}
}
