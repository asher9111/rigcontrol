//go:build !windows

package winsvc

import "testing"

func adminInstallTest(t *testing.T) { t.Skip("Windows services only") }
