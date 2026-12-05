//go:build !windows

package sas

// Send always fails: there is no Secure Attention Sequence here.
func Send() error { return ErrUnavailable }
