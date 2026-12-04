//go:build !windows

package sysinfo

import "context"

type unsupported struct{}

// New returns a System whose methods all return ErrUnsupported.
func New() System { return unsupported{} }

func (unsupported) Info(context.Context) (Info, error)                   { return Info{}, ErrUnsupported }
func (unsupported) Processes(context.Context, string) ([]Process, error) { return nil, ErrUnsupported }
func (unsupported) Kill(context.Context, int) error                      { return ErrUnsupported }
