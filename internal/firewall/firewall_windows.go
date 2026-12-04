//go:build windows

package firewall

import (
	"errors"
	"os/exec"

	"golang.org/x/sys/windows"
)

func init() {
	supported = true
	elevated = func() bool { return windows.GetCurrentProcessToken().IsElevated() }
	run = func(name string, args ...string) ([]byte, int, error) {
		out, err := exec.Command(name, args...).CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out, ee.ExitCode(), nil
		}
		return out, 0, err
	}
}
