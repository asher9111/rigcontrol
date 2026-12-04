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
	p := &transfer.Puller{
		Src:      src,
		LimitBps: spec.LimitBps,
		Parallel: spec.Parallel,
		Checksum: spec.Checksum,
		Events:   func(e transfer.Event) { out.Event(e) },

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

// ExecRunner runs exec jobs. In this plan Spec.As is accepted but the command
// always runs as the node's own account.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, j *jobs.Job, out *jobs.Output) (int, any, error) {
	spec := j.Spec.Exec
	if spec == nil || len(spec.Argv) == 0 {
		return exitError, nil, errors.New("exec job needs a command")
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
	if err == nil {
		return code, nil, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		// Killed by cancel/shutdown/timeout or an ordinary non-zero exit: the
		// manager decides state from its context; a timeout is a failure.
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return code, nil, fmt.Errorf("timed out after %s", spec.Timeout)
		}
		return code, nil, nil
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return code, nil, nil
	}
	return code, nil, err // could not start
}
