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

// PowerShell is run by full path, so a powershell.exe earlier in PATH (or in
// the working folder) is never picked up.
func TestPowerShellPath(t *testing.T) {
	env := map[string]string{"SystemRoot": `D:\Win`}
	get := func(k string) string { return env[k] }
	if got, want := powerShellPath(get), `D:\Win\System32\WindowsPowerShell\v1.0\powershell.exe`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	delete(env, "SystemRoot")
	if got, want := powerShellPath(get), `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`; got != want {
		t.Fatalf("without SystemRoot: got %q, want %q", got, want)
	}
}
