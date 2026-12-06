package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HealthWait is how long a version has to come up and answer, after a
// swap and after each start of a rollback.
const HealthWait = 60 * time.Second

// startAttempts bounds how often a rollback (re)starts the previous version.
const startAttempts = 3

var (
	pollEvery     = time.Second      // between health checks
	stopTimeout   = 30 * time.Second // for the service to stop
	healthTimeout = 3 * time.Second  // per health check
)

// ErrAlreadyRunning is returned by Controller.Start when the service is not
// stopped, e.g. the SCM's restart-on-failure started it on its own.
var ErrAlreadyRunning = errors.New("the service is already running")

// Controller is the service Swap restarts.
type Controller interface {
	// Stop stops the service and waits up to timeout for its process to
	// exit; a stopped service is not an error.
	Stop(timeout time.Duration) error
	// Start starts the stopped service; ErrAlreadyRunning when it is not
	// stopped.
	Start() error
	// Healthy asks the running node for the hex SHA-256 of its exe; ok is
	// false when it does not answer.
	Healthy(ctx context.Context) (sha string, ok bool)
}

// FS is the install dir's file system.
type FS interface {
	// Rename moves oldpath to newpath, replacing newpath if it exists.
	Rename(oldpath, newpath string) error
	// Link makes newname a hard link to oldname (newname must not exist).
	Link(oldname, newname string) error
	Remove(name string) error
	Exists(name string) bool
	// Hash returns the hex SHA-256 of the file.
	Hash(name string) (string, error)
}

// OSFS is the real file system.
type OSFS struct{}

func (OSFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (OSFS) Link(oldname, newname string) error   { return os.Link(oldname, newname) }
func (OSFS) Remove(name string) error             { return os.Remove(name) }
func (OSFS) Hash(name string) (string, error)     { return HashFile(name) }
func (OSFS) Exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

// Swap replaces dir\rc.exe with the staged dir\rc.new.exe and restarts the
// service, so that dir\rc.exe exists at every step:
//
//  1. Stop the service. If that fails nothing changes (the staged exe is
//     discarded) and the old version keeps running.
//  2. Hard-link rc.exe as rc.old.exe (replacing an older backup), then
//     rename rc.new.exe over rc.exe.
//  3. Start it and wait up to wait for the node to answer with expectSHA.
//  4. Otherwise roll back: keep the new exe as rc.failed.exe, rename
//     rc.old.exe over rc.exe, start it (stopping first whatever the SCM may
//     have restarted meanwhile, up to startAttempts times) until the node
//     answers with the previous exe's SHA, and return an error saying so.
//
// Renaming a running exe is allowed on Windows: the helper runs Swap from
// rc.new.exe itself, and an rc.exe still used by a console is moved aside.
func Swap(c Controller, fs FS, dir, expectSHA string, wait time.Duration) error {
	cur, staged := filepath.Join(dir, CurExe), filepath.Join(dir, NewExe)
	old := filepath.Join(dir, OldExe)
	if !fs.Exists(staged) {
		return fmt.Errorf("nothing to swap in: %s does not exist", staged)
	}
	oldSHA, err := fs.Hash(cur)
	if err != nil {
		trash(fs, dir, staged)
		return fmt.Errorf("read the current %s: %w (nothing was changed)", cur, err)
	}

	logf("update: stopping the service (running %s)", oldSHA)
	if err := c.Stop(stopTimeout); err != nil {
		trash(fs, dir, staged)
		return fmt.Errorf("stop the service: %w (nothing was changed; the old version keeps running)", err)
	}
	// restartOld brings the untouched old version back after a failed step.
	restartOld := func(cause error) error {
		trash(fs, dir, staged)
		logf("update: %v; starting the old version again", cause)
		if err := c.Start(); err != nil && !errors.Is(err, ErrAlreadyRunning) {
			return fmt.Errorf("%w; the old version did not start again either: %v", cause, err)
		}
		return fmt.Errorf("%w; the old version was started again", cause)
	}
	// An older backup may still be running (a console started it): moved
	// aside rather than deleted.
	trash(fs, dir, old)
	if err := fs.Link(cur, old); err != nil {
		return restartOld(fmt.Errorf("back up %s: %w", cur, err))
	}
	if _, err := replace(fs, dir, staged, cur); err != nil {
		return restartOld(fmt.Errorf("put the new version in place: %w", err))
	}

	logf("update: starting the new version")
	if err := c.Start(); err != nil {
		return rollback(c, fs, dir, oldSHA, wait, fmt.Errorf("the new version did not start: %w", err))
	}
	if !waitHealthy(c, expectSHA, wait) {
		return rollback(c, fs, dir, oldSHA, wait, fmt.Errorf("the new version did not come up and answer within %s", wait))
	}
	logf("update: the new version is running")
	return nil
}

// replace renames src over dst. If dst cannot be replaced (a running
// program holds it), dst is first moved aside to a trash name (movedAside);
// if src still cannot take its place, dst is moved back, so dst never stays
// missing.
func replace(fs FS, dir, src, dst string) (movedAside bool, err error) {
	err = fs.Rename(src, dst)
	if err == nil {
		return false, nil
	}
	aside := trashName(dir)
	if aerr := fs.Rename(dst, aside); aerr != nil {
		return false, err
	}
	if err := fs.Rename(src, dst); err != nil {
		if berr := fs.Rename(aside, dst); berr != nil {
			return false, fmt.Errorf("%w; %s could not be put back from %s: %v", err, dst, aside, berr)
		}
		return false, err
	}
	logf("update: %s was in use; moved it aside as %s", dst, aside)
	return true, nil
}

// Discard gets rid of a staged <dir>\rc.new.exe (the swap helper's own
// running image, so it is renamed aside rather than deleted), so a failed
// update does not block the next one.
func Discard(dir string) { trash(OSFS{}, dir, filepath.Join(dir, NewExe)) }

// trash gets rid of path: renamed to a trash name (works for a running exe,
// which cannot be deleted; the next upload deletes it), else removed.
func trash(fs FS, dir, path string) {
	if !fs.Exists(path) {
		return
	}
	if err := fs.Rename(path, trashName(dir)); err != nil {
		if err := fs.Remove(path); err != nil {
			logf("update: could not remove %s: %v", path, err)
		}
	}
}

func trashName(dir string) string {
	return filepath.Join(dir, strings.Replace(trashPattern, "*", fmt.Sprint(time.Now().UnixNano()), 1))
}

// waitHealthy polls c until the node answers with wantSHA or wait elapses.
// A node answering with another exe is the wrong program: it gives up at
// once.
func waitHealthy(c Controller, wantSHA string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
		sha, ok := c.Healthy(ctx)
		cancel()
		if ok {
			if strings.EqualFold(sha, wantSHA) {
				return true
			}
			logf("update: the node answers but runs %s, not %s", sha, wantSHA)
			return false
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(pollEvery)
	}
}

// rollback stops the failed new version, keeps it as rc.failed.exe, puts
// rc.old.exe back as rc.exe and starts it until the node answers with
// oldSHA.
func rollback(c Controller, fs FS, dir, oldSHA string, wait time.Duration, cause error) error {
	cur, old, failed := filepath.Join(dir, CurExe), filepath.Join(dir, OldExe), filepath.Join(dir, FailedExe)
	logf("update: %v; rolling back", cause)
	if err := c.Stop(stopTimeout); err != nil {
		logf("update: stop the new version: %v", err)
	}
	trash(fs, dir, failed)
	if err := fs.Link(cur, failed); err != nil {
		logf("update: keep the failed version as %s: %v", failed, err)
	}
	if _, err := replace(fs, dir, old, cur); err != nil {
		// rc.exe is still the failed build: start it anyway, something
		// must answer.
		err = fmt.Errorf("restore %s: %w", cur, err)
		if serr := c.Start(); serr != nil && !errors.Is(serr, ErrAlreadyRunning) {
			err = fmt.Errorf("%w; start: %v", err, serr)
		}
		logf("update: rolling back failed: %v", err)
		return fmt.Errorf("%w; rolling back failed: %w", cause, err)
	}
	for attempt := 1; attempt <= startAttempts; attempt++ {
		if attempt > 1 {
			// Whatever runs now (perhaps the failed build, restarted by the
			// SCM's recovery) is not the previous version.
			if err := c.Stop(stopTimeout); err != nil {
				logf("update: stop before start attempt %d: %v", attempt, err)
			}
		}
		if err := c.Start(); err != nil {
			logf("update: start the previous version (attempt %d): %v", attempt, err)
			continue
		}
		if waitHealthy(c, oldSHA, wait) {
			logf("update: rolled back; the previous version (%s) is running", oldSHA)
			return fmt.Errorf("%w; rolled back to the previous version", cause)
		}
		logf("update: the previous version did not answer (attempt %d)", attempt)
	}
	err := fmt.Errorf("the previous version did not come up after %d attempts", startAttempts)
	logf("update: rolling back failed: %v", err)
	return fmt.Errorf("%w; rolled back the files but %w", cause, err)
}
