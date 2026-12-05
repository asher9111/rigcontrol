//go:build windows

package acl

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

const tiSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// stockProgramFiles is Program Files' descriptor on a stock Windows 11.
const stockProgramFiles = "O:" + tiSID + "G:" + tiSID + "D:PAI(A;OICIIO;GA;;;CO)(A;OICIIO;GA;;;SY)(A;;0x1301bf;;;SY)" +
	"(A;OICIIO;GA;;;BA)(A;;0x1301bf;;;BA)(A;OICIIO;GXGR;;;BU)(A;;0x1200a9;;;BU)(A;CIIO;GA;;;" + tiSID + ")" +
	"(A;;FA;;;" + tiSID + ")(A;;0x1200a9;;;AC)(A;OICIIO;GXGR;;;AC)(A;;0x1200a9;;;S-1-15-2-2)(A;OICIIO;GXGR;;;S-1-15-2-2)"

func TestCheckProtected(t *testing.T) {
	for _, tc := range []struct {
		name, sddl string
		ok         bool
	}{
		{"stock Program Files", stockProgramFiles, true},
		{"setup folder", "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", true},
		{"SYSTEM owner", "O:SYD:P(A;;FA;;;SY)(A;;0x1200a9;;;BU)", true},
		{"deny entries ignored", "O:BAD:P(D;;FA;;;WD)(A;;FA;;;BA)", true},
		{"inherit-only Everyone ignored", "O:BAD:P(A;OICIIO;FA;;;WD)(A;;FA;;;BA)", true},
		{"Everyone full control", "O:SYD:AI(A;;FA;;;WD)(A;;FA;;;SY)(A;;FA;;;BA)", false},
		{"Users delete child", "O:BAD:P(A;;FA;;;BA)(A;;0x1200e9;;;BU)", false},
		{"Users add folder", "O:BAD:P(A;;FA;;;BA)(A;;0x4;;;BU)", false},
		{"Authenticated Users generic write", "O:BAD:P(A;;FA;;;BA)(A;;GW;;;AU)", false},
		{"Users delete", "O:BAD:P(A;;FA;;;BA)(A;;SD;;;BU)", false},
		{"Users write DAC", "O:BAD:P(A;;FA;;;BA)(A;;WD;;;BU)", false},
		{"non-admin owner", "O:BUD:P(A;;FA;;;BA)", false},
		{"user owner", "O:S-1-5-21-1-2-3-1002D:P(A;;FA;;;BA)", false},
		{"no DACL", "O:BA", false},
		{"NULL DACL", "O:BAD:NO_ACCESS_CONTROL", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.sddl)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := CheckProtected(sd); (err == nil) != tc.ok {
			t.Errorf("%s: CheckProtected = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

func TestFolderWarning(t *testing.T) {
	sd, err := windows.SecurityDescriptorFromString("O:S-1-5-21-1-2-3-1002D:P(A;;FA;;;BA)")
	if err != nil {
		t.Fatal(err)
	}
	w := folderWarning(`C:\Program Files`, CheckProtected(sd))
	want := `C:\Program Files on this PC is owned by S-1-5-21-1-2-3-1002, not by Windows (TrustedInstaller). ` +
		`Programs running as S-1-5-21-1-2-3-1002 could change files there, including RigControl's. ` +
		`To fix it, run in an admin console: icacls "C:\Program Files" /setowner "NT SERVICE\TrustedInstaller"`
	if w != want {
		t.Fatalf("warning\n got %s\nwant %s", w, want)
	}
	sd, _ = windows.SecurityDescriptorFromString("O:BAD:P(A;;FA;;;BA)(A;;0x40;;;S-1-5-21-1-2-3-1002)")
	if w := folderWarning(`C:\Program Files`, CheckProtected(sd)); !strings.Contains(w, "lets S-1-5-21-1-2-3-1002 change its entries") {
		t.Fatalf("warning %s", w)
	}
	if w := folderWarning(`C:\Program Files`, nil); w != "" {
		t.Fatalf("warning for a protected folder: %s", w)
	}
	if w := folderWarning(`C:\x`, errors.New("boom")); !strings.Contains(w, "boom") {
		t.Fatalf("warning %s", w)
	}
	// The real Program Files gives a warning or nothing, never a panic.
	t.Logf("this PC: %q", ProgramFilesWarning())
}
