//go:build windows

package screen

import (
	"errors"
	"testing"

	d3d "github.com/kirides/go-d3d"
)

// DuplicateOutput results that a retry in 2 s will not fix are unsuitable
// (60 s back-off); others stay plain or "access lost".
func TestCreationErr_Classifies(t *testing.T) {
	const eAccessDenied = 0x80070005
	for _, tc := range []struct {
		hr         uint32
		unsuitable bool
		lost       bool
	}{
		{uint32(d3d.DXGI_ERROR_UNSUPPORTED), true, false},
		{eAccessDenied, true, false},
		{uint32(d3d.DXGI_ERROR_NOT_CURRENTLY_AVAILABLE), false, false},
		{uint32(d3d.DXGI_ERROR_ACCESS_LOST), false, true},
	} {
		err := creationErr("DuplicateOutput", tc.hr)
		if err == nil {
			t.Fatalf("%#x: nil error", tc.hr)
		}
		if errors.Is(err, errDXGIUnsuitable) != tc.unsuitable || errors.Is(err, ErrAccessLost) != tc.lost {
			t.Errorf("%#x: err = %v; want unsuitable=%v lost=%v", tc.hr, err, tc.unsuitable, tc.lost)
		}
	}
	if err := creationErr("DuplicateOutput", uint32(0)); err != nil {
		t.Fatalf("S_OK: %v", err)
	}
}
