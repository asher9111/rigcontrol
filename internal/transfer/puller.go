// Package transfer pulls files from a peer onto this machine: resumable,
// verified with SHA-256, and never leaving a final-named file that failed
// verification.
package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/time/rate"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/peerapi"
)

const (
	partSuffix = ".rcpart"
	metaSuffix = ".json"

	maxVerifyFailures = 3
	mtimeSlack        = 2 * time.Second // FAT/exFAT cards store mtimes in 2 s steps
	progressEvery     = time.Second
	bufSize           = 256 << 10

	defaultParallel    = 4
	defaultRetryWindow = 15 * time.Minute
	maxBackoff         = 30 * time.Second
)

var (
	// ErrPartial is returned by PullTree when some files failed or stayed
	// locked; the Summary lists them.
	ErrPartial = errors.New("some files were not transferred")
	// ErrLocked is returned by PullFile when the source file stayed locked or
	// kept changing.
	ErrLocked = errors.New("source file is locked or still changing")

	errChanged = errors.New("source file changed during transfer")
	errVerify  = errors.New("SHA-256 verification failed")
)

// Event reports transfer progress. Kind is one of file_start, file_done,
// file_skip, file_error, file_locked or progress. Path is the source path.
type Event struct {
	Kind       string `json:"kind"`
	Path       string `json:"path,omitempty"`
	BytesDone  int64  `json:"bytes_done"`
	BytesTotal int64  `json:"bytes_total"`
	FilesDone  int    `json:"files_done"`
	FilesTotal int    `json:"files_total"`
	RateBps    int64  `json:"rate_bps"`
	Err        string `json:"error,omitempty"`
}

// Source is the peer files are pulled from; *peerapi.Client satisfies it.
type Source interface {
	List(ctx context.Context, path string, o fsops.ListOptions) ([]fsops.Entry, error)
	Stat(ctx context.Context, path string) (fsops.Entry, error)
	OpenFile(ctx context.Context, path string, offset, limitBps int64) (*peerapi.FileStream, error)
	Hash(ctx context.Context, path string) (string, int64, time.Time, error)
}

// Puller copies files from Src. Zero values mean: no rate limit, Parallel 4,
// RetryWindow 15 minutes, Backoff 1 s doubling up to 30 s.
type Puller struct {
	Src      Source
	LimitBps int64 // total for the whole pull, across parallel files
	Parallel int
	Checksum bool // compare SHA-256 instead of size+mtime to skip identical files
	// Events, when non-nil, receives events from one goroutine at a time.
	Events func(Event)
	// RetryWindow is how long the source may stay unreachable, measured from
	// the last bytes received, before the pull gives up.
	RetryWindow time.Duration
	Backoff     func(attempt int) time.Duration // attempt starts at 1
}

// FileResult is the outcome of PullFile. Status is "copied" or "skipped";
// Bytes is the file's size.
type FileResult struct {
	Status string
	Bytes  int64
}

// FileError is a file that could not be transferred.
type FileError struct {
	Path string `json:"path"`
	Err  string `json:"error"`
}

func (e FileError) Error() string { return e.Path + ": " + e.Err }

// Summary is the outcome of PullTree. Bytes is the total size of the copied
// files; Failed and Locked hold source paths.
type Summary struct {
	Copied  int         `json:"copied"`
	Skipped int         `json:"skipped"`
	Bytes   int64       `json:"bytes"`
	Failed  []FileError `json:"failed"`
	Locked  []string    `json:"locked"`
}

// PullFile copies the remote file src to the local path dst.
func (p *Puller) PullFile(ctx context.Context, src, dst string) (FileResult, error) {
	r := p.newRun(ctx)
	defer r.stop()
	var e fsops.Entry
	err := r.retry(func() (err error) { e, err = p.Src.Stat(r.ctx, src); return err })
	if err == nil && e.IsDir {
		err = permanent("source is a directory")
	}
	if err != nil {
		return FileResult{}, r.fileFailure(src, err)
	}
	e.Path = src
	r.ev.begin(1, e.Size)
	defer r.ev.final()
	if err := os.MkdirAll(fsops.LongPath(filepath.Dir(dst)), 0o755); err != nil {
		return FileResult{}, r.fileFailure(src, local(err))
	}
	var res outcome
	for _, final := range []bool{false, true} {
		if res = r.pullOne(file{e, dst}, final); res.kind != kBusy {
			break
		}
	}
	switch res.kind {
	case kCopied:
		return FileResult{Status: "copied", Bytes: e.Size}, nil
	case kSkipped:
		return FileResult{Status: "skipped", Bytes: e.Size}, nil
	case kBusy:
		return FileResult{}, fmt.Errorf("%s: %w (%v)", src, ErrLocked, res.err)
	case kFile:
		return FileResult{}, FileError{Path: src, Err: res.err.Error()}
	}
	if err := r.fatalErr(); err != nil {
		return FileResult{}, err
	}
	return FileResult{}, res.err
}

// Pull copies src, which may be a file or a directory, to dst. The
// file-or-directory decision is made inside the retry window, so a source
// that is not up yet (a node resuming at boot) is waited for. A file is
// copied to dst, or into dst when that is an existing directory; the result
// is always a Summary. o applies to directories only.
func (p *Puller) Pull(ctx context.Context, src, dst string, o fsops.ListOptions) (Summary, error) {
	r := p.newRun(ctx)
	var e fsops.Entry
	err := r.retry(func() (err error) { e, err = p.Src.Stat(r.ctx, src); return err })
	r.stop()
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return Summary{}, cerr
		}
		return Summary{}, err
	}
	if e.IsDir {
		return p.PullTree(ctx, src, dst, o)
	}
	if fi, serr := os.Stat(fsops.LongPath(dst)); serr == nil && fi.IsDir() {
		dst = filepath.Join(dst, remoteBase(src))
	}
	res, err := p.PullFile(ctx, src, dst)
	if err != nil {
		return Summary{}, err
	}
	if res.Status == "skipped" {
		return Summary{Skipped: 1}, nil
	}
	return Summary{Copied: 1, Bytes: res.Bytes}, nil
}

// remoteBase is the last element of a remote path, which may use either separator.
func remoteBase(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// PullTree copies the files under the remote directory src into dst,
// recreating the directory structure. A recursive pull without Glob or Newer
// also recreates empty folders; a filtered one creates only the folders of
// the files it copies.
func (p *Puller) PullTree(ctx context.Context, src, dst string, o fsops.ListOptions) (Summary, error) {
	r := p.newRun(ctx)
	defer r.stop()
	entries, dirEntries, failed, err := r.listTree(src, o)
	if err != nil {
		if r.ctx.Err() != nil {
			return Summary{}, r.fatalErr()
		}
		return Summary{}, fmt.Errorf("list %s: %w", src, err)
	}

	sum := Summary{Failed: failed}
	dirs := map[string]bool{dst: true}
	for _, e := range dirEntries {
		if rel, err := relPath(src, e.Path); err != nil {
			sum.Failed = append(sum.Failed, FileError{Path: e.Path, Err: err.Error()})
		} else {
			dirs[filepath.Join(dst, rel)] = true
		}
	}
	var files []file
	var total int64
	owners := map[string]string{} // collision key of a local name -> source path
	for _, e := range entries {
		rel, err := relPath(src, e.Path)
		if err != nil {
			sum.Failed = append(sum.Failed, FileError{Path: e.Path, Err: err.Error()})
			continue
		}
		d := filepath.Join(dst, rel)
		// Two source names may land on one local file (a/b vs a\b from a Linux
		// source, or names differing in case on Windows); their workers would
		// share one .rcpart. The first in listing order wins.
		names := []string{d, d + partSuffix, d + partSuffix + metaSuffix}
		if other := firstOwner(owners, names); other != "" {
			sum.Failed = append(sum.Failed, FileError{Path: e.Path, Err: "local name collides with " + other})
			continue
		}
		for _, n := range names {
			owners[collisionKey(n)] = e.Path
		}
		files = append(files, file{e, d})
		dirs[filepath.Dir(d)] = true
		total += e.Size
	}
	if err := makeDirs(dirs); err != nil {
		return Summary{}, err
	}
	r.ev.begin(len(files), total)
	defer r.ev.final()

	var mu sync.Mutex
	var deferred []file
	handle := func(f file, final bool) {
		res := r.pullOne(f, final)
		mu.Lock()
		defer mu.Unlock()
		switch res.kind {
		case kCopied:
			sum.Copied++
			sum.Bytes += f.src.Size
		case kSkipped:
			sum.Skipped++
		case kBusy:
			if final {
				sum.Locked = append(sum.Locked, f.src.Path)
			} else {
				deferred = append(deferred, f)
			}
		case kFile, kFatalFile:
			sum.Failed = append(sum.Failed, FileError{Path: f.src.Path, Err: res.err.Error()})
		}
	}
	r.pool(files, func(f file) { handle(f, false) })
	r.pool(deferred, func(f file) { handle(f, true) })

	sort.Strings(sum.Locked)
	sort.Slice(sum.Failed, func(i, j int) bool { return sum.Failed[i].Path < sum.Failed[j].Path })
	if err := r.fatalErr(); err != nil {
		return sum, err
	}
	if len(sum.Failed) > 0 || len(sum.Locked) > 0 {
		return sum, fmt.Errorf("%w: %d failed, %d locked", ErrPartial, len(sum.Failed), len(sum.Locked))
	}
	return sum, nil
}

func makeDirs(dirs map[string]bool) error {
	list := make([]string, 0, len(dirs))
	for d := range dirs {
		list = append(list, d)
	}
	sort.Strings(list)
	for _, d := range list {
		if err := fsops.Mkdir(d); err != nil {
			return fmt.Errorf("create directory: %w", err)
		}
	}
	return nil
}

// listTree lists the files to pull under src. A recursive listing has no
// folders, so for an unfiltered recursive pull it walks the folders one
// level at a time instead and also returns them, so empty ones are
// recreated. Folders it may not read are skipped, as a recursive listing
// does; other folder errors are returned in failed.
func (r *run) listTree(src string, o fsops.ListOptions) (files, dirs []fsops.Entry, failed []FileError, err error) {
	list := func(path string, o fsops.ListOptions) (es []fsops.Entry, err error) {
		err = r.retry(func() (err error) { es, err = r.p.Src.List(r.ctx, path, o); return err })
		return es, err
	}
	if !o.Recursive || o.Glob != "" || o.Newer > 0 {
		es, err := list(src, o)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, e := range es {
			if !e.IsDir {
				files = append(files, e)
			}
		}
		return files, nil, nil, nil
	}
	queue := []string{src}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		es, err := list(dir, fsops.ListOptions{})
		if err != nil {
			var pe *peerapi.Error
			switch {
			case dir == src || r.classify(err) == kFatal:
				return nil, nil, nil, err
			case errors.As(err, &pe) && (pe.Code == peerapi.CodeForbidden || pe.Code == peerapi.CodeNotFound):
			default:
				failed = append(failed, FileError{Path: dir, Err: err.Error()})
			}
			continue
		}
		for _, e := range es {
			if e.IsDir {
				dirs = append(dirs, e)
				queue = append(queue, e.Path)
			} else {
				files = append(files, e)
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, dirs, failed, nil
}

// collisionKey is the name under which the local file system tells paths
// apart: case-insensitively on Windows.
func collisionKey(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func firstOwner(owners map[string]string, names []string) string {
	for _, n := range names {
		if o, ok := owners[collisionKey(n)]; ok {
			return o
		}
	}
	return ""
}

// relPath returns the remote path p relative to the remote root, in local
// form. The remote may use either separator (and a different one from this
// machine), so paths are compared element by element with '/' and '\' alike;
// the result must stay inside the destination.
func relPath(root, p string) (string, error) {
	isSep := func(r rune) bool { return r == '/' || r == '\\' }
	var rootParts []string
	for _, s := range strings.FieldsFunc(root, isSep) {
		switch {
		case s == ".":
		case s == ".." && len(rootParts) > 0:
			rootParts = rootParts[:len(rootParts)-1]
		default:
			rootParts = append(rootParts, s)
		}
	}
	parts := strings.FieldsFunc(p, isSep)
	if len(parts) <= len(rootParts) || !slices.Equal(parts[:len(rootParts)], rootParts) {
		return "", fmt.Errorf("listed path %s is outside %s", p, root)
	}
	rel := filepath.Join(parts[len(rootParts):]...)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	return rel, nil
}

type file struct {
	src fsops.Entry
	dst string
}

type kind int

const (
	kCopied kind = iota
	kSkipped
	kBusy      // changed while read, or locked: retry later
	kFile      // this file failed
	kFatalFile // this file failed and the whole pull must stop
	kFatal     // the pull must stop (cancelled, unreachable)
	kConn      // connection trouble: back off and resume
	kVerify    // hash mismatch: discard and retry
)

type outcome struct {
	kind kind
	err  error
}

// run is the shared state of one PullFile or PullTree call.
type run struct {
	p      *Puller
	ctx    context.Context
	cancel context.CancelFunc
	lim    *rate.Limiter
	ev     *events

	lastProgress atomic.Int64 // unix nanoseconds

	mu    sync.Mutex
	fatal error // first error that stopped the run
}

func (p *Puller) newRun(ctx context.Context) *run {
	r := &run{p: p, ev: &events{fn: p.Events}}
	r.ctx, r.cancel = context.WithCancel(ctx)
	if p.LimitBps > 0 {
		r.lim = rate.NewLimiter(rate.Limit(p.LimitBps), bufSize)
	}
	r.touch()
	return r
}

func (r *run) stop() { r.cancel() }

func (r *run) touch() { r.lastProgress.Store(time.Now().UnixNano()) }

// setFatal records the first error that stops the run and cancels the
// other workers; their parts stay for a later resume.
func (r *run) setFatal(err error) {
	r.mu.Lock()
	if r.fatal == nil {
		r.fatal = err
	}
	r.mu.Unlock()
	r.cancel()
}

// fatalErr returns the error that stopped the run, or nil.
func (r *run) fatalErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fatal == nil && r.ctx.Err() != nil {
		return context.Cause(r.ctx)
	}
	return r.fatal
}

func (r *run) window() time.Duration {
	if r.p.RetryWindow > 0 {
		return r.p.RetryWindow
	}
	return defaultRetryWindow
}

func (r *run) backoff(attempt int) time.Duration {
	if r.p.Backoff != nil {
		return r.p.Backoff(attempt)
	}
	d := time.Second
	for i := 1; i < attempt && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

func (r *run) pool(files []file, fn func(file)) {
	n := r.p.Parallel
	if n <= 0 {
		n = defaultParallel
	}
	ch := make(chan file)
	var wg sync.WaitGroup
	for range min(n, len(files)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range ch {
				fn(f)
			}
		}()
	}
feed:
	for _, f := range files {
		if r.ctx.Err() != nil {
			break
		}
		select {
		case ch <- f:
		case <-r.ctx.Done():
			break feed
		}
	}
	close(ch)
	wg.Wait()
}

// classify sorts an error into what the puller should do about it.
func (r *run) classify(err error) kind {
	var le *localError
	var pe *peerapi.Error
	switch {
	case r.ctx.Err() != nil, errors.As(err, new(*unreachableError)):
		return kFatal
	case errors.Is(err, errVerify):
		return kVerify
	case errors.Is(err, errChanged):
		return kBusy
	case errors.As(err, &le):
		if isDiskFull(err) {
			return kFatalFile
		}
		return kFile
	case errors.As(err, &pe):
		if pe.Code == peerapi.CodeLocked || pe.Code == peerapi.CodeChanged {
			return kBusy
		}
		return kFile
	case errors.As(err, new(*permanentError)):
		return kFile
	}
	// Unreachable peer, reset stream, short body, TLS or protocol trouble.
	return kConn
}

// connWait backs off after a connection error. It returns a non-nil error
// when the run must stop: cancelled, or no progress for the retry window.
func (r *run) connWait(attempt int, cause error) error {
	since := time.Since(time.Unix(0, r.lastProgress.Load()))
	w := r.window()
	if since >= w {
		return &unreachableError{window: w, err: cause}
	}
	t := time.NewTimer(min(r.backoff(attempt), w-since))
	defer t.Stop()
	select {
	case <-r.ctx.Done():
		return context.Cause(r.ctx)
	case <-t.C:
		return nil
	}
}

// retry runs op until it returns nil or an error other than a connection
// error, backing off between connection errors.
func (r *run) retry(op func() error) error {
	for attempt := 1; ; attempt++ {
		err := op()
		if err == nil {
			return nil
		}
		if r.classify(err) != kConn {
			return err
		}
		if werr := r.connWait(attempt, err); werr != nil {
			return werr
		}
	}
}

// fileFailure turns an error from the start of PullFile into its result.
func (r *run) fileFailure(src string, err error) error {
	switch r.classify(err) {
	case kFatal:
		// Cancelled, or unreachable past the retry window (which sets no
		// fatal error on this path): never report success.
		if ferr := r.fatalErr(); ferr != nil {
			return ferr
		}
		return err
	case kFile, kFatalFile:
		return FileError{Path: src, Err: err.Error()}
	}
	return err // unreachable past the retry window, or locked
}

// pullOne copies one file, retrying connection errors and failed
// verifications. final is the last chance for a changed or locked file.
func (r *run) pullOne(f file, final bool) outcome {
	part := f.dst + partSuffix
	meta := part + metaSuffix
	var credit int64 // bytes of this file counted in progress
	setCredit := func(n int64) { r.ev.addBytes(n-credit, 0); credit = n }
	discard := func() { removeQuiet(part); removeQuiet(meta); setCredit(0) }

	finish := func(o outcome) outcome {
		switch o.kind {
		case kCopied:
			r.touch()
			r.ev.fileDone("file_done", f.src.Path, f.src.Size-credit)
		case kSkipped:
			r.touch()
			r.ev.fileDone("file_skip", f.src.Path, f.src.Size)
		case kBusy:
			if final {
				discard()
				r.ev.emit("file_locked", f.src.Path, o.err.Error())
			} else if !isLocked(o.err) {
				discard() // the source changed: this part is stale
			}
		case kFile:
			if errors.As(o.err, new(*localError)) {
				setCredit(0) // keep the part: its data is still good for a resume
			} else {
				discard()
			}
			r.ev.emit("file_error", f.src.Path, o.err.Error())
		case kFatalFile:
			r.ev.emit("file_error", f.src.Path, o.err.Error())
			r.setFatal(fmt.Errorf("stopping: local disk is full writing %s: %w", f.dst, o.err))
		case kFatal:
			r.setFatal(o.err)
		}
		return o
	}

	var same bool
	if err := r.retry(func() (err error) { same, err = r.identical(f); return err }); err != nil {
		return finish(outcome{r.classify(err), err})
	}
	if same {
		return finish(outcome{kind: kSkipped})
	}
	r.ev.emit("file_start", f.src.Path, "")

	verifyFailures := 0
	for attempt := 1; ; attempt++ {
		n, err := r.attempt(f, part, meta, &credit, setCredit)
		if err == nil {
			return finish(outcome{kind: kCopied})
		}
		switch k := r.classify(err); k {
		case kVerify:
			discard()
			if verifyFailures++; verifyFailures >= maxVerifyFailures {
				return finish(outcome{kFile, fmt.Errorf("%w %d times", errVerify, verifyFailures)})
			}
		case kConn:
			if n > 0 {
				attempt = 1 // the link works again; resume quickly
			}
			if werr := r.connWait(attempt, err); werr != nil {
				return finish(outcome{kFatal, werr})
			}
		case kFatal:
			if r.ctx.Err() != nil {
				err = context.Cause(r.ctx)
			}
			return finish(outcome{kFatal, err})
		default:
			return finish(outcome{k, err})
		}
	}
}

func isLocked(err error) bool {
	var pe *peerapi.Error
	return errors.As(err, &pe) && pe.Code == peerapi.CodeLocked
}

// identical reports whether dst already holds the source file.
func (r *run) identical(f file) (bool, error) {
	fi, err := os.Stat(fsops.LongPath(f.dst))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, local(err)
	}
	if fi.IsDir() || fi.Size() != f.src.Size {
		return false, nil
	}
	if !r.p.Checksum {
		d := fi.ModTime().Sub(f.src.Mtime)
		return d <= mtimeSlack && d >= -mtimeSlack, nil
	}
	sha, err := hashFile(f.dst)
	if err != nil {
		return false, local(err)
	}
	remote, _, _, err := r.p.Src.Hash(r.ctx, f.src.Path)
	if err != nil {
		return false, err
	}
	return sha == remote, nil
}

type partMeta struct {
	Size  int64     `json:"size"`
	Mtime time.Time `json:"mtime"`
}

func (m partMeta) matches(size int64, mtime time.Time) bool {
	return m.Size == size && m.Mtime.Equal(mtime)
}

// attempt makes one pass at streaming the source into part, verifying it and
// installing it as dst. It returns the bytes received in this pass.
func (r *run) attempt(f file, part, meta string, credit *int64, setCredit func(int64)) (int64, error) {
	st, err := r.p.Src.Stat(r.ctx, f.src.Path)
	if err != nil {
		return 0, err
	}
	if st.IsDir {
		return 0, permanent("source became a directory")
	}
	want := partMeta{Size: st.Size, Mtime: st.Mtime}
	offset, err := preparePart(part, meta, want)
	if err != nil {
		return 0, local(err)
	}
	setCredit(offset)

	s, err := r.p.Src.OpenFile(r.ctx, f.src.Path, offset, r.p.LimitBps)
	if err != nil {
		return 0, err
	}
	defer s.Body.Close()
	if !want.matches(s.Size, s.Mtime) {
		return 0, errChanged
	}
	n, sha, err := r.receive(s.Body, part, offset, credit)
	if err != nil {
		return n, err
	}
	trailerSHA, changed := s.Trailer()
	if changed {
		return n, errChanged
	}
	if offset == 0 {
		if sha != trailerSHA {
			return n, errVerify
		}
	} else {
		have, err := hashFile(part)
		if err != nil {
			return n, local(err)
		}
		remote, size, mtime, err := r.p.Src.Hash(r.ctx, f.src.Path)
		if err != nil {
			return n, err
		}
		if !want.matches(size, mtime) {
			return n, errChanged
		}
		if have != remote {
			return n, errVerify
		}
	}
	return n, install(part, meta, f.dst, want.Mtime)
}

// preparePart makes part and meta describe want and returns the offset to
// resume from: the part's size if it belongs to the same source version.
func preparePart(part, meta string, want partMeta) (int64, error) {
	var cur partMeta
	b, err := os.ReadFile(fsops.LongPath(meta))
	if err == nil && json.Unmarshal(b, &cur) == nil && cur.matches(want.Size, want.Mtime) {
		fi, err := os.Stat(fsops.LongPath(part))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return 0, nil
		case err != nil:
			return 0, err
		case fi.Size() <= want.Size:
			return fi.Size(), nil
		}
	}
	if err := os.Remove(fsops.LongPath(part)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	b, err = json.Marshal(want)
	if err != nil {
		return 0, err
	}
	return 0, os.WriteFile(fsops.LongPath(meta), b, 0o644)
}

// receive appends body to part from offset. When offset is 0 it also returns
// the SHA-256 of everything written.
func (r *run) receive(body io.Reader, part string, offset int64, credit *int64) (n int64, sha string, err error) {
	out, err := os.OpenFile(fsops.LongPath(part), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return 0, "", local(err)
	}
	defer func() {
		if cerr := out.Close(); cerr != nil && err == nil {
			err = local(cerr)
		}
	}()
	if _, err := out.Seek(offset, io.SeekStart); err != nil {
		return 0, "", local(err)
	}
	h := sha256.New()
	buf := make([]byte, bufSize)
	for {
		m, rerr := body.Read(buf)
		if m > 0 {
			if r.lim != nil {
				if err := r.lim.WaitN(r.ctx, m); err != nil {
					return n, "", err
				}
			}
			if _, err := out.Write(buf[:m]); err != nil {
				return n, "", local(err)
			}
			if offset == 0 {
				h.Write(buf[:m])
			}
			n += int64(m)
			*credit += int64(m)
			r.touch()
			r.ev.addBytes(int64(m), int64(m))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return n, "", rerr
		}
	}
	if err := out.Sync(); err != nil {
		return n, "", local(err)
	}
	if offset == 0 {
		sha = hex.EncodeToString(h.Sum(nil))
	}
	return n, sha, nil
}

// install gives the verified part the source mtime and renames it over dst.
func install(part, meta, dst string, mtime time.Time) error {
	if err := os.Chtimes(fsops.LongPath(part), time.Time{}, mtime); err != nil {
		return local(err)
	}
	if err := os.Rename(fsops.LongPath(part), fsops.LongPath(dst)); err != nil {
		return local(err)
	}
	removeQuiet(meta)
	return nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(fsops.LongPath(path))
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, bufSize)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func removeQuiet(path string) { _ = os.Remove(fsops.LongPath(path)) }

// localError marks a failure of a local file operation.
type localError struct{ err error }

func (e *localError) Error() string { return e.err.Error() }
func (e *localError) Unwrap() error { return e.err }

func local(err error) error {
	if err == nil {
		return nil
	}
	return &localError{err}
}

// permanentError is a per-file failure that retrying cannot fix.
type permanentError struct{ msg string }

func (e *permanentError) Error() string { return e.msg }

func permanent(msg string) error { return &permanentError{msg} }

// unreachableError reports that the source stayed unreachable for the retry
// window. It unwraps to os.ErrDeadlineExceeded so peerapi.IsUnreachable
// recognises it whatever the last connection error was.
type unreachableError struct {
	window time.Duration
	err    error
}

func (e *unreachableError) Error() string {
	return fmt.Sprintf("source unreachable: no progress for %s: %v", e.window, e.err)
}

func (e *unreachableError) Unwrap() []error { return []error{e.err, os.ErrDeadlineExceeded} }

// isDiskFull reports whether err means the local disk is out of space.
func isDiskFull(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	if runtime.GOOS == "windows" {
		return errno == 112 || errno == 39 // ERROR_DISK_FULL, ERROR_HANDLE_DISK_FULL
	}
	return errno == syscall.ENOSPC
}

// events aggregates progress and serialises calls to the Events callback.
type events struct {
	fn func(Event)

	mu                    sync.Mutex
	bytesDone, bytesTotal int64
	filesDone, filesTotal int
	received              int64 // bytes received, for the rate
	lastEmit              time.Time
	lastReceived          int64
}

func (e *events) begin(files int, bytes int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.filesTotal, e.bytesTotal = files, bytes
	e.lastEmit = time.Now()
}

// send calls fn with the counters filled in; e.mu must be held.
func (e *events) send(kind, path, errText string) {
	if e.fn == nil {
		return
	}
	ev := Event{Kind: kind, Path: path, Err: errText,
		BytesDone: e.bytesDone, BytesTotal: e.bytesTotal,
		FilesDone: e.filesDone, FilesTotal: e.filesTotal}
	if kind == "progress" {
		now := time.Now()
		if el := now.Sub(e.lastEmit); el > 0 {
			ev.RateBps = int64(float64(e.received-e.lastReceived) / el.Seconds())
		}
		e.lastEmit, e.lastReceived = now, e.received
	}
	e.fn(ev)
}

func (e *events) emit(kind, path, errText string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.send(kind, path, errText)
}

// addBytes adjusts the done count by delta (negative when a part is
// discarded) and the received count by recv, emitting progress at most once
// per progressEvery.
func (e *events) addBytes(delta, recv int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bytesDone += delta
	e.received += recv
	if time.Since(e.lastEmit) >= progressEvery {
		e.send("progress", "", "")
	}
}

// fileDone counts a finished file whose remaining rest bytes were not yet
// counted.
func (e *events) fileDone(kind, path string, rest int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bytesDone += rest
	e.filesDone++
	e.send(kind, path, "")
}

func (e *events) final() { e.emit("progress", "", "") }
