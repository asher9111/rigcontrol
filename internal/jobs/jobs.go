// Package jobs is the node's persistent job manager. Jobs run inside the node
// process, survive the CLI disconnecting, and are resumed after a restart.
// State lives in <dir>/<id>/job.json (source of truth across restarts) and
// output in <dir>/<id>/output.jsonl. The package is deliberately standalone:
// runners are injected, so it imports neither peerapi nor transfer.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Job states.
const (
	StateQueued      = "queued"
	StateRunning     = "running"
	StateDone        = "done"
	StateFailed      = "failed"
	StateCancelled   = "cancelled"
	StateInterrupted = "interrupted"
)

// Job kinds.
const (
	KindPull = "pull"
	KindExec = "exec"
)

const retention = 7 * 24 * time.Hour

// ErrNotFound is returned for an unknown job id.
var ErrNotFound = errors.New("jobs: no such job")

type PullSpec struct {
	SourceMachine, SourcePath, DestPath, Glob, Newer string
	Recursive, Checksum                              bool
	LimitBps                                         int64
	Parallel                                         int
}

type ExecSpec struct {
	Argv             []string
	Cwd, Timeout, As string
}

type Spec struct {
	Kind string // pull|exec
	Pull *PullSpec
	Exec *ExecSpec
}

type Job struct {
	ID, Machine string
	Spec        Spec
	State       string // queued|running|done|failed|cancelled|interrupted
	RequestedBy string
	Created     time.Time
	Started     time.Time
	Finished    time.Time
	ExitCode    *int
	Error       string
	Summary     json.RawMessage
}

func (j *Job) clone() *Job {
	c := *j
	if j.ExitCode != nil {
		v := *j.ExitCode
		c.ExitCode = &v
	}
	if j.Summary != nil {
		c.Summary = append(json.RawMessage(nil), j.Summary...)
	}
	return &c
}

func terminal(state string) bool {
	switch state {
	case StateDone, StateFailed, StateCancelled, StateInterrupted:
		return true
	}
	return false
}

// Runner executes one job. It must return promptly once ctx is cancelled.
type Runner interface {
	Run(ctx context.Context, j *Job, out *Output) (exitCode int, summary any, err error)
}

// entry is the in-memory state of one job.
type entry struct {
	job *Job // guarded by Manager.mu

	running         bool // a goroutine owns this job (guarded by Manager.mu)
	cancelRequested bool // guarded by Manager.mu
	cancel          context.CancelFunc

	done chan struct{} // closed when the job reaches a terminal state

	bmu   sync.Mutex
	bcast chan struct{} // closed and replaced whenever output is appended
}

func (e *entry) notify() {
	e.bmu.Lock()
	close(e.bcast)
	e.bcast = make(chan struct{})
	e.bmu.Unlock()
}

func (e *entry) waitChan() <-chan struct{} {
	e.bmu.Lock()
	defer e.bmu.Unlock()
	return e.bcast
}

type Manager struct {
	dir, machine string
	runners      map[string]Runner
	now          func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	jobs   map[string]*entry
	closed bool
}

// NewManager loads any persisted jobs from dir (unreadable job.json files are
// skipped). Call Resume to restart interrupted work.
func NewManager(dir, machine string, runners map[string]Runner, now func() time.Time) (*Manager, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{dir: dir, machine: machine, runners: runners, now: now, ctx: ctx, cancel: cancel, jobs: map[string]*entry{}}
	for _, de := range ents {
		if !de.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, de.Name(), "job.json"))
		if err != nil {
			continue
		}
		var j Job
		if json.Unmarshal(b, &j) != nil || j.ID != de.Name() {
			continue
		}
		m.jobs[j.ID] = newEntry(&j)
	}
	return m, nil
}

func newEntry(j *Job) *entry {
	e := &entry{job: j, done: make(chan struct{}), bcast: make(chan struct{})}
	if terminal(j.State) {
		close(e.done)
	}
	return e
}

func newID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (m *Manager) jobDir(id string) string { return filepath.Join(m.dir, id) }

// persist writes job.json atomically. Caller holds m.mu.
func (m *Manager) persist(j *Job) error {
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(m.jobDir(j.ID), "job.json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (m *Manager) validate(spec Spec) error {
	switch spec.Kind {
	case KindPull:
		if spec.Pull == nil {
			return errors.New("jobs: pull job needs a Pull spec")
		}
	case KindExec:
		if spec.Exec == nil {
			return errors.New("jobs: exec job needs an Exec spec")
		}
	default:
		return fmt.Errorf("jobs: unknown job kind %q", spec.Kind)
	}
	if m.runners[spec.Kind] == nil {
		return fmt.Errorf("jobs: no runner for kind %q", spec.Kind)
	}
	return nil
}

// Submit creates, persists and starts a job.
func (m *Manager) Submit(spec Spec, by string) (*Job, error) {
	if err := m.validate(spec); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("jobs: manager is closed")
	}
	var id string
	for {
		var err error
		if id, err = newID(); err != nil {
			return nil, err
		}
		if _, taken := m.jobs[id]; taken {
			continue
		}
		// Mkdir (not MkdirAll) fails if the dir exists, which covers ids on
		// disk that were not loaded.
		err = os.Mkdir(m.jobDir(id), 0o755)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return nil, err
		}
	}
	j := &Job{ID: id, Machine: m.machine, Spec: spec, State: StateQueued, RequestedBy: by, Created: m.now()}
	if err := m.persist(j); err != nil {
		os.RemoveAll(m.jobDir(id))
		return nil, err
	}
	e := newEntry(j)
	m.jobs[id] = e
	m.start(e)
	return j.clone(), nil
}

// start launches the job goroutine. Caller holds m.mu and has checked !closed.
func (m *Manager) start(e *entry) {
	ctx, cancel := context.WithCancel(m.ctx)
	e.cancel = cancel
	e.running = true
	m.wg.Add(1)
	go m.run(ctx, e)
}

func (m *Manager) run(ctx context.Context, e *entry) {
	defer m.wg.Done()
	defer e.cancel()
	id := e.job.ID

	m.mu.Lock()
	if e.cancelRequested {
		m.finish(e, StateCancelled, nil, nil, "")
		m.mu.Unlock()
		return
	}
	e.job.State = StateRunning
	e.job.Started = m.now()
	m.persist(e.job)
	snap := e.job.clone()
	m.mu.Unlock()

	f, err := os.OpenFile(filepath.Join(m.jobDir(id), "output.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		m.mu.Lock()
		m.finish(e, StateFailed, nil, nil, "open output: "+err.Error())
		m.mu.Unlock()
		return
	}
	out := &Output{f: f, e: e, now: m.now}

	code, summary, runErr := safeRun(ctx, m.runners[snap.Spec.Kind], snap, out)
	f.Close()

	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case e.cancelRequested && runErr != nil:
		m.finish(e, StateCancelled, nil, nil, "")
	case runErr == nil:
		m.finish(e, StateDone, &code, summary, "")
	case m.ctx.Err() != nil:
		// Manager shutting down: leave the job "running" on disk so Resume
		// re-runs (pull) or marks it interrupted (exec) next start.
		e.running = false
		e.notify() // wake followers; they also watch m.ctx
		return
	default:
		m.finish(e, StateFailed, &code, summary, runErr.Error())
	}
}

func safeRun(ctx context.Context, r Runner, j *Job, out *Output) (code int, summary any, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("runner panic: %v", p)
		}
	}()
	return r.Run(ctx, j, out)
}

// finish moves a job to a terminal state, persists it and wakes waiters.
// Caller holds m.mu.
func (m *Manager) finish(e *entry, state string, code *int, summary any, errMsg string) {
	j := e.job
	j.State = state
	j.Finished = m.now()
	j.Error = errMsg
	if code != nil {
		c := *code
		j.ExitCode = &c
	}
	if summary != nil {
		if b, err := json.Marshal(summary); err == nil {
			j.Summary = b
		}
	}
	m.persist(j)
	e.running = false
	close(e.done)
	e.notify()
}

// Get returns a snapshot of the job.
func (m *Manager) Get(id string) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return e.job.clone(), nil
}

// List returns snapshots of all jobs, oldest first.
func (m *Manager) List() []*Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Job, 0, len(m.jobs))
	for _, e := range m.jobs {
		out = append(out, e.job.clone())
	}
	sort.Slice(out, func(i, k int) bool {
		if !out[i].Created.Equal(out[k].Created) {
			return out[i].Created.Before(out[k].Created)
		}
		return out[i].ID < out[k].ID
	})
	return out
}

// Cancel asks a running job to stop; the state becomes "cancelled" once the
// runner returns. It does not wait (use Wait).
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.jobs[id]
	if !ok {
		return ErrNotFound
	}
	if terminal(e.job.State) {
		return fmt.Errorf("jobs: job %s already %s", id, e.job.State)
	}
	if m.closed {
		return errors.New("jobs: manager is closed")
	}
	if !e.running {
		// Not owned by any goroutine (loaded but not resumed): cancel directly.
		m.finish(e, StateCancelled, nil, nil, "")
		return nil
	}
	e.cancelRequested = true
	e.cancel()
	return nil
}

// Wait blocks until the job is terminal or ctx is done (then it returns the
// current snapshot and ctx's error). If the manager is closed first it returns
// the current (still running) snapshot and nil error.
func (m *Manager) Wait(ctx context.Context, id string) (*Job, error) {
	m.mu.Lock()
	e, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	var werr error
	select {
	case <-e.done:
	case <-m.ctx.Done():
	case <-ctx.Done():
		werr = ctx.Err()
	}
	j, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	return j, werr
}

// Resume restarts work left over from a previous run: pull jobs (and queued
// exec jobs, which never started) are re-run; running exec jobs become
// "interrupted" since re-running a command is not safe.
func (m *Manager) Resume() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("jobs: manager is closed")
	}
	var firstErr error
	for _, e := range m.jobs {
		j := e.job
		if e.running || terminal(j.State) {
			continue
		}
		if j.Spec.Kind == KindExec && j.State == StateRunning {
			j.State = StateInterrupted
			j.Finished = m.now()
			j.Error = "interrupted by node restart"
			if err := m.persist(j); err != nil && firstErr == nil {
				firstErr = err
			}
			close(e.done)
			continue
		}
		if m.runners[j.Spec.Kind] == nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("jobs: no runner for job %s kind %q", j.ID, j.Spec.Kind)
			}
			continue
		}
		j.State = StateQueued
		m.start(e)
	}
	return firstErr
}

// Prune deletes finished jobs older than 7 days and returns how many.
// Non-terminal jobs are never pruned.
func (m *Manager) Prune() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := m.now().Add(-retention)
	n := 0
	for id, e := range m.jobs {
		j := e.job
		if !terminal(j.State) || j.Finished.IsZero() || !j.Finished.Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(m.jobDir(id)); err != nil {
			continue
		}
		delete(m.jobs, id)
		n++
	}
	return n
}

// Close cancels every running job and waits for them. Jobs keep state
// "running" on disk so the next start's Resume picks them up; only Cancel
// yields "cancelled". Safe to call more than once.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	m.wg.Wait()
}

// Output is the sink a runner writes to. Each call appends one JSON line to
// output.jsonl (O_APPEND) and wakes followers.
type Output struct {
	mu  sync.Mutex
	f   *os.File
	e   *entry
	now func() time.Time
}

type record struct {
	T      string          `json:"t"`
	Stream string          `json:"stream"`
	Data   *string         `json:"data,omitempty"`
	Event  json.RawMessage `json:"event,omitempty"`
}

func (o *Output) write(r record) {
	r.T = o.now().UTC().Format(time.RFC3339Nano)
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	b = append(b, '\n')
	o.mu.Lock()
	o.f.Write(b)
	o.mu.Unlock()
	o.e.notify()
}

type streamWriter struct {
	o      *Output
	stream string
}

// Write records the whole chunk (possibly a partial line) as one record.
func (w streamWriter) Write(p []byte) (int, error) {
	s := string(p)
	w.o.write(record{Stream: w.stream, Data: &s})
	return len(p), nil
}

func (o *Output) Stdout() io.Writer { return streamWriter{o, "stdout"} }
func (o *Output) Stderr() io.Writer { return streamWriter{o, "stderr"} }

// Event records a structured progress event.
func (o *Output) Event(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(fmt.Sprint(v))
	}
	o.write(record{Stream: "event", Event: b})
}

// OpenOutput opens the job's output. With follow, reads block for new content
// (woken by a per-job broadcast, no polling) until the job finishes and the
// file is drained, then return io.EOF; Close stops following.
func (m *Manager) OpenOutput(id string, follow bool) (io.ReadCloser, error) {
	m.mu.Lock()
	e, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	p := filepath.Join(m.jobDir(id), "output.jsonl")
	f, err := os.Open(p)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		// No output yet (queued job): create so followers have a file to tail.
		if cf, cerr := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); cerr == nil {
			cf.Close()
		}
		if f, err = os.Open(p); err != nil {
			return nil, err
		}
	}
	if !follow {
		return f, nil
	}
	return &follower{f: f, e: e, mgr: m.ctx, closed: make(chan struct{})}, nil
}

type follower struct {
	f      *os.File
	e      *entry
	mgr    context.Context
	once   sync.Once
	closed chan struct{}
}

func (r *follower) Read(p []byte) (int, error) {
	for {
		// Capture the wake channel and the finished flag BEFORE reading so a
		// write or finish landing after the read is never missed.
		wake := r.e.waitChan()
		finished := false
		select {
		case <-r.e.done:
			finished = true
		default:
		}
		n, err := r.f.Read(p)
		if n > 0 {
			return n, nil
		}
		if err != nil && err != io.EOF {
			return 0, err
		}
		if finished {
			return 0, io.EOF
		}
		select {
		case <-wake:
		case <-r.e.done:
		case <-r.closed:
			return 0, io.EOF
		case <-r.mgr.Done():
			return 0, io.EOF
		}
	}
}

func (r *follower) Close() error {
	r.once.Do(func() { close(r.closed) })
	return r.f.Close()
}
