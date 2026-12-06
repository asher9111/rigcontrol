// Package update replaces a node's rc.exe with one pushed by a group member:
// the running service stages and verifies the upload (Stager), and a detached
// helper swaps it in and restarts the service, rolling back when the new one
// does not come up (Swap).
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxSize is the largest rc.exe a node accepts.
const MaxSize = 100 << 20

// File names in the install dir.
const (
	CurExe    = "rc.exe"        // the service's program
	NewExe    = "rc.new.exe"    // a verified upload waiting to be swapped in
	OldExe    = "rc.old.exe"    // the previous rc.exe, kept after an update
	FailedExe = "rc.failed.exe" // an update that was rolled back
	LockFile  = "update.lock"   // held by the swap helper while it works
	partExe   = "rc.new.exe.part"
	// trashPattern names files a swap moved aside because they could not be
	// deleted (a running exe); the next upload deletes them.
	trashPattern = "rc.trash.*.exe"
)

// staleAfter: an rc.new.exe or update.lock older than this is left over from
// an update that died, and no longer blocks a new one.
const staleAfter = 5 * time.Minute

var (
	// ErrNotService: the node is not running as the installed service, so
	// there is no service to restart with a new exe.
	ErrNotService = errors.New("this PC's node is not running as the installed RigControl service (install it with `rc service install`)")
	// ErrShaMismatch: the upload's SHA-256 is not the one announced.
	ErrShaMismatch = errors.New("the uploaded file does not match its SHA-256 (damaged in transit?)")
	// ErrTooLarge: the upload is larger than MaxSize or than announced.
	ErrTooLarge = fmt.Errorf("the upload is larger than %d MB or than announced", MaxSize>>20)
	// ErrInProgress: another update is being staged or swapped in.
	ErrInProgress = errors.New("an update is already in progress on this PC")
)

// logf receives the swap helper's progress (the caller points the standard
// logger at update.log); tests replace it.
var logf = log.Printf

// Options configures a Stager. Zero fields get the defaults noted.
type Options struct {
	// Dir is the install dir (default: the folder of this process's exe).
	Dir string
	// DataDir is passed to the helper (--data-dir) for its log and config.
	DataDir string
	// Service is the SCM name the helper restarts.
	Service string
	// IsService reports whether the node runs under the SCM (default: never).
	IsService func() bool
	// SelfSHA is the hex SHA-256 of the running exe (default OwnSHA).
	SelfSHA func() string
	// Launch starts the swap helper exe with args, detached (default
	// LaunchDetached). Tests inject a fake: nothing else may launch it.
	Launch func(exe string, args []string) error
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Stager receives uploads for one node. It is the peer API's Updater.
type Stager struct {
	o  Options
	fs FS // file operations of the viewer swap (tests fake a running viewer)

	mu   sync.Mutex
	busy bool // an upload is streaming
}

// New returns a Stager with o's defaults filled in.
func New(o Options) *Stager {
	if o.Dir == "" {
		if exe, err := os.Executable(); err == nil {
			o.Dir = filepath.Dir(exe)
		}
	}
	if o.IsService == nil {
		o.IsService = func() bool { return false }
	}
	if o.SelfSHA == nil {
		o.SelfSHA = OwnSHA
	}
	if o.Launch == nil {
		o.Launch = LaunchDetached
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Stager{o: o, fs: OSFS{}}
}

// Stage reads size bytes of body into rc.new.exe in the install dir, checks
// them against sha256hex and launches the swap helper, which replaces rc.exe
// and restarts the service a moment later. It reports upToDate (and does
// nothing) when the upload is the exe already running. Errors: ErrNotService,
// ErrTooLarge, ErrShaMismatch, ErrInProgress, or a failure to write or
// launch.
func (s *Stager) Stage(ctx context.Context, body io.Reader, size int64, sha256hex, version string) (upToDate bool, err error) {
	sha := strings.ToLower(sha256hex)
	if own := s.o.SelfSHA(); sha != "" && sha == strings.ToLower(own) {
		return true, nil
	}
	if !s.o.IsService() {
		return false, ErrNotService
	}
	if size > MaxSize {
		return false, ErrTooLarge
	}
	if size <= 0 {
		return false, errors.New("empty upload")
	}
	if s.o.Dir == "" {
		return false, errors.New("the install folder is unknown")
	}

	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return false, ErrInProgress
	}
	s.busy = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
	}()
	if s.inProgress() {
		return false, ErrInProgress
	}
	s.emptyTrash()

	staged := filepath.Join(s.o.Dir, NewExe)
	if err := s.receive(ctx, body, size, sha, filepath.Join(s.o.Dir, partExe), staged); err != nil {
		return false, err
	}
	args := []string{"service", "swap", "--service", s.o.Service, "--dir", s.o.Dir,
		"--expect-version", version, "--expect-sha", sha}
	if s.o.DataDir != "" {
		args = append(args, "--data-dir", s.o.DataDir)
	}
	if err := s.o.Launch(staged, args); err != nil {
		os.Remove(staged)
		return false, fmt.Errorf("start the update helper: %w", err)
	}
	return false, nil
}

// Updating reports whether an update is staged or being swapped in (the
// helper holds its lock while the new version proves itself).
func (s *Stager) Updating() bool { return s.inProgress() }

// emptyTrash deletes what earlier swaps moved aside (best effort: a file
// still in use stays for the next time).
func (s *Stager) emptyTrash() {
	ms, _ := filepath.Glob(filepath.Join(s.o.Dir, trashPattern))
	for _, m := range ms {
		os.Remove(m)
	}
}

// inProgress reports whether a staged exe or the helper's lock is fresh.
func (s *Stager) inProgress() bool {
	for _, n := range []string{NewExe, LockFile} {
		if fi, err := os.Stat(filepath.Join(s.o.Dir, n)); err == nil && s.o.Now().Sub(fi.ModTime()) < staleAfter {
			return true
		}
	}
	return false
}

// receive writes exactly size bytes of body to the temp file part, verifies
// their hash and renames part to dst; nothing is left behind on failure.
func (s *Stager) receive(ctx context.Context, body io.Reader, size int64, sha, part, dst string) (err error) {
	f, err := os.Create(part)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(part)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, size+1))
	switch {
	case err != nil:
		return fmt.Errorf("receive the upload: %w", err)
	case ctx.Err() != nil:
		return ctx.Err()
	case n > size:
		return ErrTooLarge
	case n < size:
		return fmt.Errorf("the upload ended after %d of %d bytes", n, size)
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		return ErrShaMismatch
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(part, dst)
}

// A held lock is touched every lockRefresh so it never looks stale while a
// long rollback runs, but only for lockRefreshFor (more than the helper's
// worst case, about 6 minutes): a hung helper's lock goes stale after that.
var (
	lockRefresh    = time.Minute
	lockRefreshFor = 8 * time.Minute
)

// HoldLock marks an update as in progress in dir until release is called (or
// for staleAfter after its holder dies).
func HoldLock(dir string) (release func(), err error) {
	p := filepath.Join(dir, LockFile)
	if err := os.WriteFile(p, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(lockRefresh)
		defer t.Stop()
		limit := time.NewTimer(lockRefreshFor)
		defer limit.Stop()
		for {
			select {
			case <-done:
				return
			case <-limit.C:
				<-done
				return
			case <-t.C:
				// The limit wins over a tick that is ready at the same time:
				// select picks randomly among ready cases, and a hung holder's
				// lock must go stale once lockRefreshFor has passed.
				select {
				case <-limit.C:
					<-done
					return
				default:
				}
				now := time.Now()
				_ = os.Chtimes(p, now, now)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-stopped
			os.Remove(p)
		})
	}, nil
}

// HashFile returns the hex SHA-256 of the file at path.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// OwnSHA is the hex SHA-256 of this process's exe, computed on first use and
// cached ("" if it cannot be read).
var OwnSHA = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		log.Printf("rc: cannot find my own exe: %v", err)
		return ""
	}
	sha, err := HashFile(exe)
	if err != nil {
		log.Printf("rc: cannot hash %s: %v", exe, err)
		return ""
	}
	return sha
})
