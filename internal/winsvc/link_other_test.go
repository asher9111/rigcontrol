//go:build !windows

package winsvc

import (
	"os"
	"testing"
)

func dirLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
