// Package fsops implements the file operations exposed to peers: listing,
// stat, mkdir, move and remove. All paths are absolute; every OS call goes
// through LongPath so paths beyond MAX_PATH work on Windows.
package fsops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrExists is returned by Move when the destination already exists.
var ErrExists = errors.New("destination already exists")

// ErrVolumeRoot is returned by Remove for a volume root such as C:\ or /.
var ErrVolumeRoot = errors.New("refusing to remove a volume root")

// Entry describes one file or directory.
type Entry struct {
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Size  int64     `json:"size"`
	Mtime time.Time `json:"mtime"`
	IsDir bool      `json:"is_dir"`
}

// ListOptions filters List. Glob matches the base name; Newer keeps only
// files modified within that duration before Now (default time.Now).
type ListOptions struct {
	Glob      string           `json:"glob,omitempty"`
	Newer     time.Duration    `json:"newer,omitempty"`
	Recursive bool             `json:"recursive,omitempty"`
	Now       func() time.Time `json:"-"`
}

func entryFor(path string, info fs.FileInfo) Entry {
	return Entry{
		Name:  info.Name(),
		Path:  path,
		Size:  info.Size(),
		Mtime: info.ModTime().UTC(),
		IsDir: info.IsDir(),
	}
}

func absClean(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path must be absolute: %q", p)
	}
	return filepath.Clean(p), nil
}

// List returns the entries under root sorted by Path. Non-recursive mode lists
// the directory's direct children, directories included; recursive mode walks
// the tree and lists files only, skipping anything it may not read.
func List(root string, o ListOptions) ([]Entry, error) {
	abs, err := absClean(root)
	if err != nil {
		return nil, err
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	var cutoff time.Time
	if o.Newer > 0 {
		cutoff = now().Add(-o.Newer)
	}
	keep := func(e Entry) bool {
		if o.Glob != "" {
			ok, err := filepath.Match(foldCase(o.Glob), foldCase(e.Name))
			if err != nil || !ok {
				return false
			}
		}
		return e.IsDir || cutoff.IsZero() || e.Mtime.After(cutoff)
	}

	var out []Entry
	long := LongPath(abs)
	if !o.Recursive {
		des, err := os.ReadDir(long)
		if err != nil {
			return nil, err
		}
		for _, de := range des {
			info, err := de.Info()
			if err != nil {
				continue // vanished or unreadable
			}
			if e := entryFor(filepath.Join(abs, de.Name()), info); keep(e) {
				out = append(out, e)
			}
		}
	} else {
		err = filepath.WalkDir(long, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				if p == long {
					return err
				}
				if errors.Is(err, fs.ErrPermission) {
					if de != nil && de.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				return err
			}
			if de.IsDir() {
				return nil
			}
			info, err := de.Info()
			if err != nil {
				return nil
			}
			rel, err := filepath.Rel(long, p)
			if err != nil {
				return err
			}
			if e := entryFor(filepath.Join(abs, rel), info); keep(e) {
				out = append(out, e)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Stat describes one path.
func Stat(path string) (Entry, error) {
	abs, err := absClean(path)
	if err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(LongPath(abs))
	if err != nil {
		return Entry{}, err
	}
	return entryFor(abs, info), nil
}

// Mkdir creates path and any missing parents.
func Mkdir(path string) error {
	abs, err := absClean(path)
	if err != nil {
		return err
	}
	return os.MkdirAll(LongPath(abs), 0o755)
}

// Move renames src to dst, refusing to replace an existing dst. Moves across
// volumes fail with the underlying rename error.
func Move(src, dst string) error {
	s, err := absClean(src)
	if err != nil {
		return err
	}
	d, err := absClean(dst)
	if err != nil {
		return err
	}
	return renameNoReplace(LongPath(s), LongPath(d))
}

// renameChecked is the non-atomic fallback: check dst, then rename.
func renameChecked(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return ErrExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(src, dst)
}

// Remove deletes a file or directory; recursive is required for a non-empty
// directory. A missing path is fs.ErrNotExist and a volume root is refused.
func Remove(path string, recursive bool) error {
	abs, err := absClean(path)
	if err != nil {
		return err
	}
	if filepath.Dir(abs) == abs {
		return ErrVolumeRoot
	}
	long := LongPath(abs)
	if _, err := os.Lstat(long); err != nil {
		return err
	}
	if recursive {
		return os.RemoveAll(long)
	}
	return os.Remove(long)
}

func foldCase(s string) string {
	if caseInsensitive {
		return strings.ToLower(s)
	}
	return s
}
