// Package sysinfo reports host facts, lists processes and kills them.
package sysinfo

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"rigcontrol/internal/desktop"
)

var (
	// ErrProtected is returned by Kill for PID 0, PID 4 and our own PID.
	ErrProtected = errors.New("sysinfo: process is protected")
	// ErrNotFound is returned by Kill when the PID does not exist.
	ErrNotFound = errors.New("sysinfo: no such process")
	// ErrUnsupported is returned on platforms without a backend.
	ErrUnsupported = desktop.ErrUnsupported
)

// Info describes the host. Monitors and RCVersion are filled by the caller.
type Info struct {
	OS           string            `json:"os"`
	Version      string            `json:"version"`
	Hostname     string            `json:"hostname"`
	Uptime       time.Duration     `json:"-"`
	CPULoad      float64           `json:"cpu_load"` // 0..100
	RAMTotal     uint64            `json:"ram_total"`
	RAMUsed      uint64            `json:"ram_used"`
	LoggedInUser string            `json:"logged_in_user"`
	Monitors     []desktop.Monitor `json:"monitors"`
	RCVersion    string            `json:"rc_version"`
}

type infoJSON Info

type infoWire struct {
	infoJSON
	UptimeS float64 `json:"uptime_s"`
}

// MarshalJSON emits Uptime as uptime_s (seconds).
func (i Info) MarshalJSON() ([]byte, error) {
	return json.Marshal(infoWire{infoJSON(i), i.Uptime.Seconds()})
}

// UnmarshalJSON reads uptime_s back into Uptime.
func (i *Info) UnmarshalJSON(b []byte) error {
	var w infoWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*i = Info(w.infoJSON)
	i.Uptime = time.Duration(w.UptimeS * float64(time.Second))
	return nil
}

// Process is one running process. CPUSeconds is cumulative, not a percentage.
type Process struct {
	PID        int       `json:"pid"`
	Name       string    `json:"name"`
	User       string    `json:"user"`
	CPUSeconds float64   `json:"cpu_seconds"`
	MemBytes   uint64    `json:"mem_bytes"`
	Started    time.Time `json:"started"`
}

// System is the host-inspection surface.
type System interface {
	Info(ctx context.Context) (Info, error)
	// Processes lists processes whose exe name contains nameFilter (case-insensitive).
	Processes(ctx context.Context, nameFilter string) ([]Process, error)
	Kill(ctx context.Context, pid int) error
}
