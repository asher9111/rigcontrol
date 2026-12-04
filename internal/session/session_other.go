//go:build !windows

package session

import "os/exec"

type unsupported struct{}

// NewWTS returns a Launcher whose methods all return ErrUnsupported.
func NewWTS() Launcher { return unsupported{} }

func (unsupported) PrepareUserCmd(*exec.Cmd) (func(), error)  { return func() {}, ErrUnsupported }
func (unsupported) StartAsUser([]string, string) (int, error) { return 0, ErrUnsupported }

// SpawnAgent returns ErrUnsupported.
func SpawnAgent(string, []string) (int, uint32, error) { return 0, 0, ErrUnsupported }

// ActiveSession reports no session.
func ActiveSession() (uint32, bool) { return 0, false }
