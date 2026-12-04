package disks

import (
	"fmt"
	"sync"

	"golang.org/x/sys/windows"
)

// List enumerates logical drives. A drive that cannot be probed (an empty
// card reader, say) is listed with empty label, filesystem and sizes.
// errorModeMu serialises probing: the error mode is process-wide.
var errorModeMu sync.Mutex

func List() ([]Disk, error) {
	errorModeMu.Lock()
	defer errorModeMu.Unlock()
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	// Keep Windows from showing "no disk in drive" dialogs while probing.
	old := windows.SetErrorMode(windows.SEM_FAILCRITICALERRORS)
	defer windows.SetErrorMode(old)
	var out []Disk
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := fmt.Sprintf("%c:\\", 'A'+i)
		out = append(out, probe(root))
	}
	return out, nil
}

func probe(root string) Disk {
	d := Disk{Root: root}
	switch windows.GetDriveType(windows.StringToUTF16Ptr(root)) {
	case windows.DRIVE_FIXED:
		d.Type = TypeFixed
	case windows.DRIVE_REMOVABLE:
		d.Type = TypeRemovable
	case windows.DRIVE_REMOTE:
		d.Type = TypeNetwork
	case windows.DRIVE_CDROM:
		d.Type = TypeCDROM
	case windows.DRIVE_RAMDISK:
		d.Type = TypeRAM
	default:
		d.Type = TypeUnknown
	}
	d.Transferable = transferable(d.Type)

	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return d
	}
	var label, fsName [windows.MAX_PATH + 1]uint16
	if err := windows.GetVolumeInformation(rootPtr, &label[0], uint32(len(label)), nil, nil, nil, &fsName[0], uint32(len(fsName))); err == nil {
		d.Label = windows.UTF16ToString(label[:])
		d.FS = windows.UTF16ToString(fsName[:])
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(rootPtr, &avail, &total, &free); err == nil {
		d.Total, d.Free = total, avail
	}
	return d
}
