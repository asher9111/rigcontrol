package winsvc

import (
	"strings"
	"testing"
)

// A quote in a path must not end the PowerShell string early.
func TestShortcutScript_QuotesPaths(t *testing.T) {
	s := shortcutScript(`C:\Users\O'Brien\RigControl Viewer.lnk`, `C:\Program Files\Rig'Control\rc-viewer.exe`)
	for _, want := range []string{
		`CreateShortcut('C:\Users\O''Brien\RigControl Viewer.lnk')`,
		`$s.TargetPath = 'C:\Program Files\Rig''Control\rc-viewer.exe'`,
		`$s.WorkingDirectory = 'C:\Program Files\Rig''Control'`,
		`$s.Description = 'RigControl Viewer'`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
}
