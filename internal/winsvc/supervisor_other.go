//go:build !windows

package winsvc

import (
	"context"
	"net"
)

// ListenAgentPipe is not supported off Windows.
func ListenAgentPipe(string) (net.Listener, error) { return nil, ErrUnsupported }

func dialAgent(context.Context, string, int) (net.Conn, error) { return nil, ErrUnsupported }

func killPID(int) error { return ErrUnsupported }

// WaitProcess is not supported off Windows.
func WaitProcess(context.Context, int) error { return ErrUnsupported }
