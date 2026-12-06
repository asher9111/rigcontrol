package update

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// File names of the viewer in the install dir.
const (
	ViewerExe  = "rc-viewer.exe"
	viewerNew  = "rc-viewer.new.exe"      // a verified upload, a moment before it takes ViewerExe's place
	viewerPart = "rc-viewer.new.exe.part" // an upload being received
)

// ViewerResult is what UpdateViewer did.
type ViewerResult struct {
	// UpToDate: the installed viewer is this file already; nothing was done.
	UpToDate bool `json:"up_to_date"`
	// InUse: a viewer window was open, so the old file was moved aside; open
	// windows keep running it until they are closed.
	InUse bool `json:"in_use"`
}

// UpdateViewer reads size bytes of body (an rc-viewer.exe), checks them
// against sha256hex and puts them in the install dir in place of the viewer
// (or as it, when none is installed). Nothing restarts: the next viewer
// window runs the new file. Errors: ErrNotService, ErrTooLarge,
// ErrShaMismatch, ErrInProgress, or a failure to write or swap.
func (s *Stager) UpdateViewer(ctx context.Context, body io.Reader, size int64, sha256hex string) (ViewerResult, error) {
	sha := strings.ToLower(sha256hex)
	if !s.o.IsService() {
		return ViewerResult{}, ErrNotService
	}
	if size > MaxSize {
		return ViewerResult{}, ErrTooLarge
	}
	if size <= 0 {
		return ViewerResult{}, errors.New("empty upload")
	}
	if s.o.Dir == "" {
		return ViewerResult{}, errors.New("the install folder is unknown")
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return ViewerResult{}, ErrInProgress
	}
	s.busy = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
	}()

	cur := filepath.Join(s.o.Dir, ViewerExe)
	if have, err := HashFile(cur); err == nil && have == sha {
		return ViewerResult{UpToDate: true}, nil
	}
	s.emptyTrash()
	staged := filepath.Join(s.o.Dir, viewerNew)
	if err := s.receive(ctx, body, size, sha, filepath.Join(s.o.Dir, viewerPart), staged); err != nil {
		return ViewerResult{}, err
	}
	aside, err := replace(s.fs, s.o.Dir, staged, cur)
	if err != nil {
		os.Remove(staged)
		return ViewerResult{}, err
	}
	return ViewerResult{InUse: aside}, nil
}
