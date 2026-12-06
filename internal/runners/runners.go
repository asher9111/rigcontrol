// Package runners holds the job runners the node registers with the job
// manager. It sits above jobs, transfer and peerapi so none of them import
// each other in a cycle.
package runners

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/jobs"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/session"
	"rigcontrol/internal/transfer"
)

// Exit codes reported by the pull runner (see the CLI exit-code contract).
const (
	exitOK          = 0
	exitError       = 1
	exitUnreachable = 3
	exitPartial     = 4
)

// PullRunner runs pull jobs on this node.
type PullRunner struct {
	// Dial connects to the source machine, identified by fingerprint when
	// fp is non-empty, else by name. The returned func releases the
	// connection and is called when the job ends.
	Dial func(machine, fp string) (transfer.Source, func(), error)
	// RetryWindow and Backoff are passed to the Puller (zero = its defaults).
	RetryWindow time.Duration
	Backoff     func(attempt int) time.Duration
}

func (r *PullRunner) Run(ctx context.Context, j *jobs.Job, out *jobs.Output) (int, any, error) {
	spec := j.Spec.Pull
	if spec == nil {
		return exitError, nil, errors.New("pull job without a pull spec")
	}
	var newer time.Duration
	if spec.Newer != "" {
		d, err := time.ParseDuration(spec.Newer)
		if err != nil {
			return exitError, nil, fmt.Errorf("invalid newer %q: %w", spec.Newer, err)
		}
		newer = d
	}
	src, closeSrc, err := r.Dial(spec.SourceMachine, spec.SourceFingerprint)
	if err != nil {
		return dialCode(err), nil, err
	}
	if closeSrc != nil {
		defer closeSrc()
	}
	var prog jobs.Progress // touched only by Events, which the puller serialises
	p := &transfer.Puller{
		Src:      src,
		LimitBps: spec.LimitBps,
		Parallel: spec.Parallel,
		Checksum: spec.Checksum,
		Events: func(e transfer.Event) {
			out.Event(e)
			prog = progressOf(prog, e)
			out.SetProgress(prog)
		},

		RetryWindow: r.RetryWindow,
		Backoff:     r.Backoff,
	}
	if p.Parallel <= 0 {
		p.Parallel = 4
	}

	sum, err := p.Pull(ctx, spec.SourcePath, spec.DestPath, fsops.ListOptions{
		Glob: spec.Glob, Newer: newer, Recursive: spec.Recursive,
	})
	return pullCode(err), sum, err
}

// progressOf is a pull job's progress after event e. Only "progress" events
// measure the speed; the others keep the last one.
func progressOf(prev jobs.Progress, e transfer.Event) jobs.Progress {
	p := jobs.Progress{BytesDone: e.BytesDone, BytesTotal: e.BytesTotal,
		FilesDone: int64(e.FilesDone), FilesTotal: int64(e.FilesTotal), RateBps: prev.RateBps}
	if e.Kind == "progress" {
		p.RateBps = e.RateBps
	}
	return p
}

func dialCode(err error) int {
	if peerapi.IsUnreachable(err) {
		return exitUnreachable
	}
	return exitError
}

func pullCode(err error) int {
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, transfer.ErrPartial):
		return exitPartial
	case peerapi.IsUnreachable(err):
		return exitUnreachable
	}
	return exitError
}

// ExecRunner runs exec jobs.
type ExecRunner struct {
	// Launcher starts programs as the logged-in user (service mode). Nil means
	// foreground mode: every command runs as the node's own account.
	Launcher session.Launcher
	// Machine is this node's name, used in the no-user-session message.
	Machine string
	// Logf receives diagnostics from user-session launches (nil: none).
	Logf func(format string, args ...any)
}

func (r ExecRunner) Run(ctx context.Context, j *jobs.Job, out *jobs.Output) (int, any, error) {
	spec := j.Spec.Exec
	if spec == nil || len(spec.Argv) == 0 {
		return exitError, nil, errors.New("exec job needs a command")
	}
	switch spec.As {
	case "", "user", "system":
	default:
		return exitError, nil, fmt.Errorf("invalid as %q (use user or system)", spec.As)
	}
	if spec.Timeout != "" {
		d, err := time.ParseDuration(spec.Timeout)
		if err != nil {
			return exitError, nil, fmt.Errorf("invalid timeout %q: %w", spec.Timeout, err)
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	if r.Launcher != nil && spec.As != "system" {
		return r.runAsUser(ctx, spec, out)
	}
	return runCmd(ctx, spec, out)
}

// runAsUser runs the command as the logged-in user through the Launcher. On
// cancel or timeout it kills the process tree, waits for Wait to return and
// only then closes the handles.
func (r ExecRunner) runAsUser(ctx context.Context, spec *jobs.ExecSpec, out *jobs.Output) (int, any, error) {
	if ctx.Err() != nil {
		return execResult(ctx, spec.Timeout, -1, nil, true) // cancelled before starting
	}
	p, err := r.Launcher.StartUser(session.UserSpec{
		Argv: spec.Argv, Cwd: spec.Cwd, Stdout: out.Stdout(), Stderr: out.Stderr(), Logf: r.Logf,
	})
	if err != nil {
		if errors.Is(err, session.ErrNoUserSession) {
			return -1, nil, fmt.Errorf("no_user_session: nobody is logged in on %s — use --as system", r.Machine)
		}
		return -1, nil, err
	}
	defer p.Close() // after Wait has returned (see below)
	done := make(chan struct{})
	reaped := make(chan struct{})
	killed := false
	go func() {
		defer close(reaped)
		select {
		case <-ctx.Done():
			killed = true
			p.Kill()
		case <-done:
		}
	}()
	code, err := p.Wait()
	close(done)
	<-reaped // Kill has returned: Close never races it
	return execResult(ctx, spec.Timeout, code, err, killed)
}

// runCmd runs the command as the node's own account.
func runCmd(ctx context.Context, spec *jobs.ExecSpec, out *jobs.Output) (int, any, error) {
	cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = spec.Cwd
	cmd.Stdout = out.Stdout()
	cmd.Stderr = out.Stderr()
	var mu sync.Mutex
	var pt *tree
	// Cancel (context done or timeout) kills the whole process tree, not just
	// the direct child.
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if pt != nil {
			return pt.kill()
		}
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 5 * time.Second // don't hang on pipes held by grandchildren
	prepare(cmd)
	err := cmd.Start()
	if err == nil {
		mu.Lock()
		pt = attach(cmd)
		if pt != nil && ctx.Err() != nil {
			pt.kill() // cancelled before the tree was attached
		}
		mu.Unlock()
		err = cmd.Wait()
		if pt != nil {
			pt.release()
		}
	}
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	return execResult(ctx, spec.Timeout, code, err, false)
}

// execResult classifies how a command ended. err is nil, an *exec.ExitError
// or exec.ErrWaitDelay when it ran to an end; anything else means it could
// not be started or waited for. killed reports that we killed it on ctx.
func execResult(ctx context.Context, timeout string, code int, err error, killed bool) (int, any, error) {
	if err == nil && !killed {
		return code, nil, nil
	}
	var ee *exec.ExitError
	if err == nil || errors.As(err, &ee) || (killed && ctx.Err() != nil) {
		// Killed by cancel/shutdown/timeout or an ordinary non-zero exit: the
		// manager decides state from its context; a timeout is a failure.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return code, nil, fmt.Errorf("timed out after %s", timeout)
		}
		return code, nil, nil
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return code, nil, nil
	}
	return code, nil, err // could not start
}
