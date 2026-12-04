package cli

import "testing"

func TestProcessExitCode(t *testing.T) {
	for _, c := range []struct {
		code int
		goos string
		want int
	}{
		{0, "linux", 0}, {4, "linux", 4}, {255, "linux", 255},
		{256, "linux", 1}, {-1, "linux", 1}, {-1073741819, "darwin", 1},
		{256, "windows", 256}, {-1073741819, "windows", -1073741819},
	} {
		if got := processExitCode(c.code, c.goos); got != c.want {
			t.Errorf("processExitCode(%d, %s) = %d, want %d", c.code, c.goos, got, c.want)
		}
	}
}
