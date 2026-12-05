// Package xfer holds the one way RigControl starts a copy: a pull job on the
// destination machine. `rc cp`, pull and push and the viewer's file manager
// all go through Copy, so they submit exactly the same job.
package xfer

import (
	"context"
	"time"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/rpath"
)

// NodeAPI is this PC's node as seen by the CLI or the viewer.
type NodeAPI interface {
	// Client returns a peer API client for machine ("" = this node's /local routes).
	Client(machine string) *peerapi.Client
	// Resolve resolves a machine name or alias to its canonical name and fingerprint.
	Resolve(ctx context.Context, machine string) (localapi.Resolved, error)
}

// Options are the optional parts of a copy (the flags of `rc cp`).
type Options struct {
	Glob     string        // only names matching this pattern
	Newer    time.Duration // only files modified within this long (0 = any)
	Checksum bool          // compare contents, not size and time, to skip
	LimitBps int64         // speed limit in bytes per second (0 = none)
	Parallel int           // files copied at the same time (0 = default)
}

// MachineError is a failure while talking about Machine.
type MachineError struct {
	Machine string
	Err     error
}

func (e *MachineError) Error() string { return e.Err.Error() }
func (e *MachineError) Unwrap() error { return e.Err }

// Copy submits a pull job on dstMachine that copies src to dstDir (a folder is
// copied with everything below it; a file goes into dstDir when that is an
// existing folder, else becomes dstDir). The job runs on the destination, which
// may not know this PC's aliases, so canonical names and the source's
// fingerprint are sent. Copying within one machine is the same job with that
// machine on both sides.
func Copy(ctx context.Context, n NodeAPI, src rpath.Path, dstMachine, dstDir string, o Options) (*jobs.Job, error) {
	s, err := n.Resolve(ctx, src.Machine)
	if err != nil {
		return nil, &MachineError{src.Machine, err}
	}
	d, err := n.Resolve(ctx, dstMachine)
	if err != nil {
		return nil, &MachineError{dstMachine, err}
	}
	spec := jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: s.Name, SourceFingerprint: s.Fingerprint, SourcePath: src.Path, DestPath: dstDir,
		Glob: o.Glob, Checksum: o.Checksum, LimitBps: o.LimitBps, Parallel: o.Parallel,
		// The runner stats the source: a folder is copied with everything
		// below it, a file ignores the flag.
		Recursive: true,
	}}
	if o.Newer > 0 {
		spec.Pull.Newer = o.Newer.String()
	}
	j, err := n.Client(d.Name).SubmitJob(ctx, spec)
	if err != nil {
		return nil, &MachineError{d.Name, err}
	}
	return j, nil
}
