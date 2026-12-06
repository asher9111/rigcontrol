// Package jobs is the node's persistent job manager. Jobs run inside the node
// process, survive the CLI disconnecting, and are resumed after a restart.
// State lives in <dir>/<id>/job.json (source of truth across restarts) and
// output in <dir>/<id>/output.jsonl. The package is deliberately standalone:
// runners are injected, so it imports neither peerapi nor transfer.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
	"unicode/utf8"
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
	SourceMachine string `json:"source_machine"`
	// SourceFingerprint, when set, identifies the source machine; the
	// destination finds it by key, so a name or alias only the submitting PC
	// knows still works. Empty: SourceMachine is resolved by name.
	SourceFingerprint string `json:"source_fingerprint,omitempty"`
	SourcePath        string `json:"source_path"`
	DestPath          string `json:"dest_path"`
	Glob              string `json:"glob"`
	Newer             string `json:"newer"`
	Recursive         bool   `json:"recursive"`
	Checksum          bool   `json:"checksum"`
	LimitBps          int64  `json:"limit_bps"`
	Parallel          int    `json:"parallel"`
}

type ExecSpec struct {
	Argv    []string `json:"argv"`
	Cwd     string   `json:"cwd"`
	Timeout string   `json:"timeout"`
	As      string   `json:"as"`
}

type Spec struct {
	Kind string    `json:"kind"` // pull|exec
	Pull *PullSpec `json:"pull"`
	Exec *ExecSpec `json:"exec"`
}

// Progress is a running pull's byte and file counters, as last reported by its
// runner (the puller reports about once a second). It stays at its final values
// when the job ends.
type Progress struct {
	BytesDone  int64 `json:"bytes_done"`
	BytesTotal int64 `json:"bytes_total"`
	FilesDone  int64 `json:"files_done"`
	FilesTotal int64 `json:"files_total"`
	// RateBps is the copy speed over the last second or so (bytes/s; 0 while
	// stalled, absent from nodes before 0.3.5).
	RateBps int64 `json:"rate_bps,omitempty"`
}

type Job struct {
	ID          string          `json:"id"`
	Machine     string          `json:"machine"`
	Spec        Spec            `json:"spec"`
	State       string          `json:"state"` // queued|running|done|failed|cancelled|interrupted
	RequestedBy string          `json:"requested_by"`
	Created     time.Time       `json:"created"`
	Started     time.Time       `json:"started"`
	Finished    time.Time       `json:"finished"`
	ExitCode    *int            `json:"exit_code,omitempty"`
	Error       string          `json:"error,omitempty"`
	Summary     json.RawMessage `json:"summary,omitempty"`
	Progress    *Progress       `json:"progress,omitempty"`
}

// MarshalJSON omits Started/Finished while unset instead of printing year 0001.
func (j Job) MarshalJSON() ([]byte, error) {
	type plain Job
	aux := struct {
		plain
		Started  *time.Time `json:"started,omitempty"`
		Finished *time.Time `json:"finished,omitempty"`
	}{plain: plain(j)}
	if !j.Started.IsZero() {
		aux.Started = &j.Started
	}
	if !j.Finished.IsZero() {
		aux.Finished = &j.Finished
	}
	return json.Marshal(aux)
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
	if j.Progress != nil {
		p := *j.Progress
		c.Progress = &p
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
// The manager decides the terminal state from its own context first: after
// Cancel the job is "cancelled", and during node shutdown it stays "running"
// for Resume, whatever the runner returns (even (code, nil, nil) from a killed
// process). Only otherwise does a non-nil error mean "failed".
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

	persistHook func(*Job) error // test hook: fail a persist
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
		m.load(de.Name())
	}
	return m, nil
}

// logf reports recovery problems (stderr by default; tests override it).
var logf = log.Printf

func readJob(path, id string) (*Job, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var j Job
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	if j.ID != id {
		return nil, fmt.Errorf("id %q does not match folder %q", j.ID, id)
	}
	return &j, nil
}

// load recovers one job folder. job.json is the source of truth; if it is
// missing or corrupt (e.g. power loss mid-write) job.json.tmp, the last fully
// synced write, is used instead. A folder with neither is logged and, when
// older than the retention period, removed; a recent one is left alone (it
// may be a Submit that crashed before its first write) but is not listed.
func (m *Manager) load(id string) {
	d := m.jobDir(id)
	p := filepath.Join(d, "job.json")
	j, err := readJob(p, id)
	if err != nil {
		var terr error
		if j, terr = readJob(p+".tmp", id); terr == nil {
			logf("jobs: %s: job.json unusable (%v); recovered from job.json.tmp", id, err)
			if rerr := os.Rename(p+".tmp", p); rerr != nil {
				logf("jobs: %s: restoring job.json: %v", id, rerr)
			}
		}
	} else {
		os.Remove(p + ".tmp") // stale leftover from an interrupted write
	}
	if j == nil {
		logf("jobs: %s: no usable job.json (%v); not loaded", id, err)
		if fi, serr := os.Stat(d); serr == nil && m.now().Sub(fi.ModTime()) > retention {
			logf("jobs: %s: older than retention, removing folder", id)
			os.RemoveAll(d)
		}
		return
	}
	m.jobs[id] = newEntry(j)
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

// persist writes job.json atomically: temp file, fsync, rename. Caller holds m.mu.
func (m *Manager) persist(j *Job) error {
	if m.persistHook != nil {
		if err := m.persistHook(j); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(m.jobDir(j.ID), "job.json")
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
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
	e.job.Progress = nil // a resumed job counts again from the start
	if perr := m.persist(e.job); perr != nil {
		// Disk would still say queued, and Resume re-runs queued jobs: never
		// start work whose state we could not record.
		m.finish(e, StateFailed, nil, nil, "could not record running state: "+perr.Error())
		m.mu.Unlock()
		return
	}
	snap := e.job.clone()
	m.mu.Unlock()

	f, err := os.OpenFile(filepath.Join(m.jobDir(id), "output.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		m.mu.Lock()
		m.finish(e, StateFailed, nil, nil, "open output: "+err.Error())
		m.mu.Unlock()
		return
	}
	out := &Output{f: f, e: e, m: m, now: m.now}

	code, summary, runErr := safeRun(ctx, m.runners[snap.Spec.Kind], snap, out)
	out.flush()
	f.Close()

	m.mu.Lock()
	defer m.mu.Unlock()
	// Classify by context first: a runner may return (code, nil, nil) when
	// its killed process exits, which must not look like success.
	switch {
	case e.cancelRequested:
		m.finish(e, StateCancelled, nil, nil, "")
	case m.ctx.Err() != nil:
		// Manager shutting down: leave the job "running" on disk so Resume
		// re-runs (pull) or marks it interrupted (exec) next start.
		e.running = false
		e.notify() // wake followers; they also watch m.ctx
	case runErr != nil:
		m.finish(e, StateFailed, &code, summary, runErr.Error())
	default:
		m.finish(e, StateDone, &code, summary, "")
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
	perr := m.persist(j)
	if perr != nil {
		perr = m.persist(j) // one retry
	}
	if perr != nil {
		logf("jobs: %s: recording state %s failed: %v", j.ID, state, perr)
		msg := "state not persisted: " + perr.Error()
		if j.Error != "" {
			msg = j.Error + "; " + msg
		}
		j.Error = msg
	}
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
	m   *Manager
	now func() time.Time

	smu     sync.Mutex
	streams map[string]*streamWriter
}

// record is one line of output.jsonl. A stdout/stderr chunk that is valid
// UTF-8 is stored as text in Data; any other chunk (e.g. a console program's
// OEM code page) is stored byte-exact as base64 in DataB64.
type record struct {
	T       string          `json:"t"`
	Stream  string          `json:"stream"`
	Data    *string         `json:"data,omitempty"`
	DataB64 string          `json:"data_b64,omitempty"`
	Event   json.RawMessage `json:"event,omitempty"`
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

// streamWriter records one output stream. A UTF-8 sequence cut off at the end
// of a chunk is held back and prepended to the next one (or flushed when the
// job ends), so a character split across two pipe reads stays whole.
type streamWriter struct {
	o      *Output
	stream string

	mu    sync.Mutex
	carry []byte
}

// Write records the chunk (possibly a partial line) as one record.
func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	data := append(w.carry, p...)
	w.carry = nil
	if cut := incompleteTail(data); cut < len(data) {
		w.carry = append([]byte(nil), data[cut:]...)
		data = data[:cut]
	}
	w.emit(data)
	return len(p), nil
}

// flush records any held-back bytes.
func (w *streamWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	data := w.carry
	w.carry = nil
	w.emit(data)
}

func (w *streamWriter) emit(data []byte) {
	if len(data) == 0 {
		return
	}
	r := record{Stream: w.stream}
	if utf8.Valid(data) {
		s := string(data)
		r.Data = &s
	} else {
		r.DataB64 = base64.StdEncoding.EncodeToString(data)
	}
	w.o.write(r)
}

// incompleteTail returns where a trailing, possibly incomplete UTF-8 sequence
// starts in b (len(b) when b ends on a complete character or invalid byte).
func incompleteTail(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax+1; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return i
			}
			break
		}
	}
	return len(b)
}

func (o *Output) streamWriter(name string) *streamWriter {
	o.smu.Lock()
	defer o.smu.Unlock()
	if o.streams == nil {
		o.streams = map[string]*streamWriter{}
	}
	w := o.streams[name]
	if w == nil {
		w = &streamWriter{o: o, stream: name}
		o.streams[name] = w
	}
	return w
}

func (o *Output) Stdout() io.Writer { return o.streamWriter("stdout") }
func (o *Output) Stderr() io.Writer { return o.streamWriter("stderr") }

// flush records bytes the streams still hold back; the job has ended.
func (o *Output) flush() {
	o.smu.Lock()
	ws := make([]*streamWriter, 0, len(o.streams))
	for _, w := range o.streams {
		ws = append(ws, w)
	}
	o.smu.Unlock()
	for _, w := range ws {
		w.flush()
	}
}

// SetProgress publishes the job's counters (Job.Progress). It is kept in memory
// and written with the job's final state, so it is cheap to call often.
func (o *Output) SetProgress(p Progress) {
	o.m.mu.Lock()
	o.e.job.Progress = &p
	o.m.mu.Unlock()
}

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
