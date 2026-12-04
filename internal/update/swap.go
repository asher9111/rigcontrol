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

// HealthWait is how long the new version has to come up and answer before
// Swap rolls it back.
const HealthWait = 60 * time.Second

var (
	pollEvery     = time.Second      // between health checks
	stopTimeout   = 30 * time.Second // for the service to stop
	healthTimeout = 3 * time.Second  // per health check
)

// Controller is the service Swap restarts.
type Controller interface {
	// Stop stops the service and waits up to timeout for its process to
	// exit; a stopped service is not an error.
	Stop(timeout time.Duration) error
	Start() error
	// Healthy asks the running node for the hex SHA-256 of its exe; ok is
	// false when it does not answer.
	Healthy(ctx context.Context) (sha string, ok bool)
}

// FS is the install dir's file system.
type FS interface {
	// Rename moves oldpath to newpath, replacing newpath if it exists.
	Rename(oldpath, newpath string) error
	Remove(name string) error
	Exists(name string) bool
}

// OSFS is the real file system.
type OSFS struct{}

func (OSFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (OSFS) Remove(name string) error             { return os.Remove(name) }
func (OSFS) Exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

// Swap replaces dir\rc.exe with the staged dir\rc.new.exe and restarts the
// service: Stop; rc.exe → rc.old.exe (replacing an older backup); rc.new.exe
// → rc.exe; Start; then it waits up to wait for the node to answer with
// expectSHA. If the new version does not start or answer in time, Swap puts
// rc.old.exe back (the new one is kept as rc.failed.exe), starts the old
// version and returns an error saying it rolled back. If the service cannot
// be stopped, nothing is changed. (Renaming a running exe is allowed on
// Windows: the helper runs Swap from rc.new.exe itself.)
func Swap(c Controller, fs FS, dir, expectSHA string, wait time.Duration) error {
	cur, staged := filepath.Join(dir, CurExe), filepath.Join(dir, NewExe)
	old, failed := filepath.Join(dir, OldExe), filepath.Join(dir, FailedExe)
	if !fs.Exists(staged) {
		return fmt.Errorf("nothing to swap in: %s does not exist", staged)
	}

	logf("update: stopping the service")
	if err := c.Stop(stopTimeout); err != nil {
		return fmt.Errorf("stop the service: %w (nothing was changed; the old version keeps running)", err)
	}
	// restartOld brings the untouched old version back after a failed rename.
	restartOld := func(cause error) error {
		logf("update: %v; starting the old version again", cause)
		if err := c.Start(); err != nil {
			return fmt.Errorf("%w; the old version did not start again either: %v", cause, err)
		}
		return fmt.Errorf("%w; the old version was started again", cause)
	}
	if fs.Exists(old) {
		if err := fs.Remove(old); err != nil {
			logf("update: remove the older backup %s: %v (it will be replaced)", old, err)
		}
	}
	if err := fs.Rename(cur, old); err != nil {
		return restartOld(fmt.Errorf("move %s aside: %w", cur, err))
	}
	if err := fs.Rename(staged, cur); err != nil {
		cause := fmt.Errorf("put the new version in place: %w", err)
		if rerr := fs.Rename(old, cur); rerr != nil {
			cause = fmt.Errorf("%w; restoring %s also failed: %v", cause, cur, rerr)
		}
		return restartOld(cause)
	}

	logf("update: starting the new version")
	if err := c.Start(); err != nil {
		return rollback(c, fs, cur, old, failed, fmt.Errorf("the new version did not start: %w", err))
	}
	if !waitHealthy(c, expectSHA, wait) {
		return rollback(c, fs, cur, old, failed, fmt.Errorf("the new version did not come up and answer within %s", wait))
	}
	logf("update: the new version is running")
	return nil
}

// waitHealthy polls c until the node answers with expectSHA or wait elapses.
func waitHealthy(c Controller, expectSHA string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	reported := ""
	for {
		ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
		sha, ok := c.Healthy(ctx)
		cancel()
		if ok && strings.EqualFold(sha, expectSHA) {
			return true
		}
		if ok && sha != reported {
			logf("update: the node answers but runs %s, not %s", sha, expectSHA)
			reported = sha
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(pollEvery)
	}
}

// rollback stops the failed new version, keeps it as rc.failed.exe, puts
// rc.old.exe back as rc.exe and starts it.
func rollback(c Controller, fs FS, cur, old, failed string, cause error) error {
	logf("update: %v; rolling back", cause)
	if err := c.Stop(stopTimeout); err != nil {
		logf("update: stop the new version: %v", err)
	}
	if fs.Exists(failed) {
		if err := fs.Remove(failed); err != nil {
			logf("update: remove %s: %v", failed, err)
		}
	}
	if err := fs.Rename(cur, failed); err != nil {
		logf("update: keep the failed version as %s: %v", failed, err)
	}
	var errs []error
	if err := fs.Rename(old, cur); err != nil {
		errs = append(errs, fmt.Errorf("restore %s: %w", cur, err))
	}
	if err := c.Start(); err != nil {
		errs = append(errs, fmt.Errorf("start the previous version: %w", err))
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w; rolling back failed: %w", cause, errors.Join(errs...))
	}
	logf("update: rolled back to the previous version")
	return fmt.Errorf("%w; rolled back to the previous version", cause)
}
