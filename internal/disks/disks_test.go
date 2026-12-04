//go:build windows

package disks

import "testing"

func TestDisks_ListHasSystemDrive(t *testing.T) {
	ds, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Root == "C:\\" && d.Type == "fixed" && d.Transferable && d.Total > 0 {
			return
		}
	}
	t.Fatalf("no fixed system drive in %+v", ds)
}
