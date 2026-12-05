package xfer_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/testenv"
	"rigcontrol/internal/xfer"
)

// pipeNode is a NodeAPI over a test node's control pipe.
type pipeNode struct{ n *testenv.Node }

func (p pipeNode) Client(machine string) *peerapi.Client {
	base := "http://local"
	if machine != "" {
		base += "/m/" + url.PathEscape(machine)
	}
	return &peerapi.Client{Base: base, HTTP: p.n.Local()}
}

func (p pipeNode) Resolve(ctx context.Context, machine string) (localapi.Resolved, error) {
	var r localapi.Resolved
	err := p.Client("").Do(ctx, http.MethodGet, "/local/resolve?machine="+url.QueryEscape(machine), nil, &r)
	return r, err
}

func TestXferCopy_SameJobAsCLI(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	work := ns[1]
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.fits"), []byte("frame"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()

	cases := []struct {
		name  string
		flags []string
		o     xfer.Options
	}{
		{"plain", nil, xfer.Options{}},
		{"all options", []string{"--glob", "*.fits", "--checksum", "--limit", "5MB/s", "--parallel", "2", "--newer", "2d"},
			xfer.Options{Glob: "*.fits", Checksum: true, LimitBps: 5_000_000, Parallel: 2, Newer: 48 * time.Hour}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"cp", "--detach", "--json"}, c.flags...)
			out, errs, code := work.RC(append(args, "rig:"+src, "work:"+dst)...)
			if code != 0 {
				t.Fatalf("rc cp: %d %s %s", code, out, errs)
			}
			var cli struct{ Job jobs.Job }
			if err := json.Unmarshal([]byte(out), &cli); err != nil {
				t.Fatalf("%v: %s", err, out)
			}

			// The viewer's node on the same PC, naming the source by an alias-free name.
			got, err := xfer.Copy(context.Background(), pipeNode{work}, rpath.Path{Machine: "rig", Path: src}, "work", dst, c.o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Machine != "work" || cli.Job.Machine != "work" {
				t.Fatalf("job machines: %q vs %q", got.Machine, cli.Job.Machine)
			}
			if !reflect.DeepEqual(got.Spec, cli.Job.Spec) {
				a, _ := json.Marshal(got.Spec)
				b, _ := json.Marshal(cli.Job.Spec)
				t.Fatalf("spec differs\nCopy: %s\nrc:   %s", a, b)
			}
			if got.Spec.Pull.SourceFingerprint == "" || !got.Spec.Pull.Recursive {
				t.Fatalf("spec: %+v", got.Spec.Pull)
			}
		})
	}
}

func TestXferCopy_UnknownMachineNamesIt(t *testing.T) {
	n := testenv.StartNode(t, "rig")
	_, err := xfer.Copy(context.Background(), pipeNode{n}, rpath.Path{Machine: "nope", Path: `C:\x`}, "rig", `C:\y`, xfer.Options{})
	var me *xfer.MachineError
	if err == nil || !asMachineErr(err, &me) || me.Machine != "nope" {
		t.Fatalf("err = %#v", err)
	}
}

func asMachineErr(err error, out **xfer.MachineError) bool {
	for err != nil {
		if m, ok := err.(*xfer.MachineError); ok {
			*out = m
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
