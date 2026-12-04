//go:build linux

package fsops

import (
	"errors"

	"golang.org/x/sys/unix"
)

// renameNoReplace renames src to dst atomically, failing with ErrExists if dst
// exists. Where renameat2 is unsupported it falls back to a check then rename.
func renameNoReplace(src, dst string) error {
	err := unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EEXIST):
		return ErrExists
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EINVAL):
		return renameChecked(src, dst)
	}
	return err
}
