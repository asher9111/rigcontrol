//go:build !windows

package setup

import (
	"errors"
	"os"
)

// Off Windows (only the tests use these) the temp folders are plain 0700 ones.

func systemTempRoot() string { return os.TempDir() }

func mkdirTempAdminOnly(root, pattern string) (string, error) { return os.MkdirTemp(root, pattern) }

func moveFileDelayed(string) error { return errors.New("not supported") }

func lockSetup() (func(), error) { return func() {}, nil }

func installedVersion() string { return "" }
