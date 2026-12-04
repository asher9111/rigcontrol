package peerapi_test

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
)

func TestFile_Locked(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, _ := writeRand(t, 1000)
	name, _ := windows.UTF16PtrFromString(fsops.LongPath(p))
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)

	_, err = c.OpenFile(context.Background(), p, 0, 0)
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != 423 || pe.Code != peerapi.CodeLocked {
		t.Fatalf("want 423 locked, got %v", err)
	}
	if _, _, _, err = c.Hash(context.Background(), p); !errors.As(err, &pe) || pe.Code != peerapi.CodeLocked {
		t.Fatalf("hash: want locked, got %v", err)
	}
}
