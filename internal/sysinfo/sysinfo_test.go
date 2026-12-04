//go:build windows

package sysinfo

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestInfo_Sane(t *testing.T) {
	in, err := New().Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if in.Uptime <= 0 || in.RAMTotal <= in.RAMUsed || in.RAMUsed == 0 || in.CPULoad < 0 || in.CPULoad > 100 {
		t.Fatalf("insane info: %+v", in)
	}
	if in.OS == "" || in.Version == "" || in.Hostname == "" {
		t.Fatalf("missing identity: %+v", in)
	}
	b, _ := json.Marshal(in)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if _, ok := m["uptime_s"].(float64); !ok {
		t.Fatalf("uptime_s missing: %s", b)
	}
	var back Info
	if err := json.Unmarshal(b, &back); err != nil || back.Uptime.Round(time.Millisecond) != in.Uptime.Round(time.Millisecond) {
		t.Fatalf("roundtrip: %v %v", err, back.Uptime)
	}
}

func TestInfo_CancelledCtx(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New().Info(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
}

func TestProcesses_FindsSelf(t *testing.T) {
	exe, _ := os.Executable()
	ps, err := New().Processes(context.Background(), strings.ToUpper(filepath.Base(exe)))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.PID == os.Getpid() {
			if p.MemBytes == 0 || p.Started.IsZero() {
				t.Fatalf("self fields empty: %+v", p)
			}
			return
		}
	}
	t.Fatalf("own pid %d not in %d results", os.Getpid(), len(ps))
}

func TestKill_KillsChild(t *testing.T) {
	cmd := exec.Command("ping", "-n", "30", "127.0.0.1")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err := New().Kill(context.Background(), cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("child still running")
	}
	// now gone: killing again reports not found
	if err := New().Kill(context.Background(), cmd.Process.Pid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestKill_RefusesSelfAndSystem(t *testing.T) {
	for _, pid := range []int{0, 4, os.Getpid()} {
		if err := New().Kill(context.Background(), pid); !errors.Is(err, ErrProtected) {
			t.Fatalf("pid %d: want ErrProtected, got %v", pid, err)
		}
	}
}

func TestKill_RejectsBadPIDs(t *testing.T) {
	for _, pid := range []int{-1, math.MaxUint32 + 1} {
		err := New().Kill(context.Background(), pid)
		if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrProtected) {
			t.Fatalf("pid %d: want plain invalid-pid error, got %v", pid, err)
		}
	}
	if err := checkKillPID(os.Getpid() + 100000); err != nil {
		t.Fatalf("ordinary pid rejected: %v", err)
	}
}

func TestKill_NeverKillsCriticalProcess(t *testing.T) {
	found := 0
	for _, name := range []string{"csrss.exe", "wininit.exe"} {
		ps, err := New().Processes(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			found++
			err := New().Kill(context.Background(), p.PID)
			if err == nil {
				t.Fatalf("Kill(%s pid %d) succeeded", p.Name, p.PID)
			}
			if !errors.Is(err, ErrProtected) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Fatalf("Kill(%s pid %d): unexpected error %v", p.Name, p.PID, err)
			}
		}
	}
	if found == 0 {
		t.Skip("no critical process visible")
	}
}
