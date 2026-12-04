//go:build !windows

package disks

import "golang.org/x/sys/unix"

// List reports the root filesystem as the only disk.
func List() ([]Disk, error) {
	d := Disk{Root: "/", Type: TypeFixed, Transferable: true}
	var st unix.Statfs_t
	if err := unix.Statfs("/", &st); err == nil {
		d.Total = uint64(st.Blocks) * uint64(st.Bsize)
		d.Free = uint64(st.Bavail) * uint64(st.Bsize)
	}
	return []Disk{d}, nil
}
