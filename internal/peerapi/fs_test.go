package peerapi_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
)

func TestPeerFS_ListAndStatOverTLS(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	ctx := context.Background()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "x.fits"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "y.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	es, err := c.List(ctx, root, fsops.ListOptions{Glob: "*.fits", Newer: time.Hour, Recursive: true})
	if err != nil || len(es) != 1 || es[0].Name != "x.fits" || es[0].Size != 5 {
		t.Fatalf("list: %v %+v", err, es)
	}
	e, err := c.Stat(ctx, filepath.Join(root, "x.fits"))
	if err != nil || e.Size != 5 {
		t.Fatalf("stat: %v %+v", err, e)
	}
	d := filepath.Join(root, "new", "dir")
	if err := c.Mkdir(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := c.Move(ctx, filepath.Join(root, "x.fits"), filepath.Join(root, "z.fits")); err != nil {
		t.Fatal(err)
	}
	err = c.Move(ctx, filepath.Join(root, "y.txt"), filepath.Join(root, "z.fits"))
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != 409 || pe.Code != peerapi.CodeExists {
		t.Fatalf("move onto existing: %v", err)
	}
	if err := c.Remove(ctx, filepath.Join(root, "new"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Error("not removed")
	}
	ds, err := c.Disks(ctx)
	if err != nil || len(ds) == 0 {
		t.Fatalf("disks: %v %+v", err, ds)
	}
}

func TestPeerFS_NotFound(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	missing := filepath.Join(t.TempDir(), "nope")
	for name, err := range map[string]error{
		"stat": func() error { _, err := c.Stat(context.Background(), missing); return err }(),
		"list": func() error { _, err := c.List(context.Background(), missing, fsops.ListOptions{}); return err }(),
		"rm":   c.Remove(context.Background(), missing, false),
	} {
		var pe *peerapi.Error
		if !errors.As(err, &pe) || pe.Status != 404 || pe.Code != peerapi.CodeNotFound {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPeerFS_BadRequests(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	ctx := context.Background()
	var pe *peerapi.Error
	if _, err := c.Stat(ctx, "relative/path"); !errors.As(err, &pe) || pe.Status != 400 {
		t.Errorf("relative: %v", err)
	}
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	if err := c.Remove(ctx, root, false); !errors.As(err, &pe) || pe.Status != 400 {
		t.Errorf("volume root: %v", err)
	}
}
