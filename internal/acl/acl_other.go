//go:build !windows

// Package acl locks down the node's data folder.
package acl

// SecureDataDir is a no-op off Windows (the data folder is created 0700).
func SecureDataDir(string) error { return nil }

// ProgramFilesWarning is "" off Windows.
func ProgramFilesWarning() string { return "" }
