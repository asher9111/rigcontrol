package service_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/jobs"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/service"
	"rigcontrol/internal/testenv"
)

func TestService_StartStop(t *testing.T) {
	n := testenv.StartNode(t, "rig")

	var self struct {
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
		Addr        string `json:"addr"`
		Group       struct {
			Member bool `json:"member"`
		} `json:"group"`
	}
	if err := n.LocalJSON(http.MethodGet, "/local/self", nil, &self); err != nil {
		t.Fatal(err)
	}
	if self.Name != "rig" || len(self.Fingerprint) != 32 || self.Group.Member {
		t.Fatalf("self = %+v", self)
	}
	if self.Addr != n.Addr() {
		t.Fatalf("self addr %q, want %q", self.Addr, n.Addr())
	}

	// A second node cannot take the same control pipe or peer port.
	cfg := n.Cfg
	cfg.DataDir = t.TempDir()
	cfg.Port = n.Port()
	cfg.Pipe = testenv.UniquePipe()
	if s, err := service.Start(context.Background(), cfg); err == nil {
		s.Stop()
		t.Fatal("second node started on a port in use")
	} else if !strings.Contains(err.Error(), "in use") {
		t.Fatalf("port conflict error not clear: %v", err)
	}
	cfg.Port = 0
	cfg.Pipe = n.Cfg.Pipe
	cfg.DataDir = n.Cfg.DataDir // on non-Windows the socket lives in DataDir
	if s, err := service.Start(context.Background(), cfg); err == nil {
		s.Stop()
		t.Fatal("second node started on a control pipe in use")
	} else if !strings.Contains(err.Error(), "in use") {
		t.Fatalf("pipe conflict error not clear: %v", err)
	}

	start := time.Now()
	n.Stop()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Stop took %v", d)
	}
	// Everything is released: the pipe is gone and the port can be bound again.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://local/local/self", nil)
	hc := localapi.Dial(n.Cfg)
	if resp, err := hc.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("control pipe still answering after Stop")
	}
	hc.CloseIdleConnections()
	ln, err := net.Listen("tcp", n.Addr())
	if err != nil {
		t.Fatalf("peer port not released: %v", err)
	}
	ln.Close()

	// The node starts again on the same data dir and pipe with the same identity.
	n.Start()
	var again struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := n.LocalJSON(http.MethodGet, "/local/self", nil, &again); err != nil {
		t.Fatal(err)
	}
	if again.Fingerprint != self.Fingerprint {
		t.Fatalf("identity changed across restart: %s -> %s", self.Fingerprint, again.Fingerprint)
	}
}

func TestLocalProxy_SelfAndPeer(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig := ns[0]

	for _, m := range []string{"rig", "work"} {
		info, err := rig.Peer(m).Info(context.Background())
		if err != nil {
			t.Fatalf("/m/%s/v1/info: %v", m, err)
		}
		if info.Name != m {
			t.Fatalf("/m/%s/v1/info answered by %q", m, info.Name)
		}
	}

	// The in-process self route is audited as the local user, the proxied
	// call on the peer as this node.
	if !auditHas(t, rig.Cfg.DataDir, func(e audit.Event) bool {
		if runtime.GOOS == "windows" && e.Peer == "local:unknown" {
			return false // the pipe client's account must be resolved
		}
		return e.Action == "GET /v1/info" && strings.HasPrefix(e.Peer, "local:") && len(e.Peer) > len("local:")
	}) {
		t.Fatal("self route not audited as local:<user>")
	}
	if !auditHas(t, ns[1].Cfg.DataDir, func(e audit.Event) bool {
		return e.Action == "GET /v1/info" && e.Peer == "rig"
	}) {
		t.Fatal("proxied call not audited on the peer as rig")
	}
}

func TestLocalProxy_UnknownMachine(t *testing.T) {
	n := testenv.StartNode(t, "rig")
	_, err := n.Peer("nosuch").Info(context.Background())
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusNotFound || pe.Code != "unknown_machine" {
		t.Fatalf("err = %v, want 404 unknown_machine", err)
	}
}

func TestLocalProxy_Unreachable(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	ns[1].Stop()
	_, err := ns[0].Peer("work").Info(context.Background())
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadGateway || pe.Code != "unreachable" {
		t.Fatalf("err = %v, want 502 unreachable", err)
	}
}

// A registry entry whose address now leads to a different (even member)
// machine must not be served by that machine.
func TestLocalProxy_FingerprintMismatchRefused(t *testing.T) {
	ns := testenv.Group(t, "rig", "work", "nas")
	rig, nas := ns[0], ns[2]
	wp, err := rig.Svc.Peers().Resolve("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.Svc.Peers().Upsert(peers.Peer{Name: "work", Fingerprint: wp.Fingerprint, Addr: nas.Addr()}); err != nil {
		t.Fatal(err)
	}
	since := time.Now().UTC()
	_, err = rig.Peer("work").Info(context.Background())
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadGateway || pe.Code != "wrong_machine" {
		t.Fatalf("err = %v, want 502 wrong_machine", err)
	}
	if auditHasSince(t, nas.Cfg.DataDir, since, func(e audit.Event) bool { return e.Action == "GET /v1/info" }) {
		t.Fatal("request reached the wrong machine")
	}
}

func TestGroup_ThreeNodesSeeEachOther(t *testing.T) {
	ns := testenv.Group(t, "rig", "work", "nas")
	for _, n := range ns {
		var ms []struct {
			Name        string `json:"name"`
			Fingerprint string `json:"fingerprint"`
			Online      bool   `json:"online"`
			Member      bool   `json:"member"`
			Version     string `json:"version"`
		}
		if err := n.LocalJSON(http.MethodGet, "/local/machines", nil, &ms); err != nil {
			t.Fatal(err)
		}
		online := map[string]bool{}
		for _, m := range ms {
			if m.Online && m.Member && m.Version != "" && len(m.Fingerprint) == 32 {
				online[m.Name] = true
			}
		}
		for _, want := range []string{"rig", "work", "nas"} {
			if !online[want] {
				t.Errorf("%s: %s not listed online: %+v", n.Name, want, ms)
			}
		}
	}
}

func TestMachines_OfflineWithinProbeTimeout(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	ns[1].Stop()
	start := time.Now()
	var ms []struct {
		Name   string `json:"name"`
		Online bool   `json:"online"`
	}
	if err := ns[0].LocalJSON(http.MethodGet, "/local/machines", nil, &ms); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("machines took %v", d)
	}
	for _, m := range ms {
		if m.Name == "work" && m.Online {
			t.Fatal("stopped node listed online")
		}
	}
}

func TestJobsResumeAfterRestart(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig, work := ns[0], ns[1]

	// 4 MiB at 1 MiB/s: about four seconds, so the pull is mid-way at Stop.
	src := filepath.Join(work.Cfg.DataDir, "frames", "light_0001.fits")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "light_0001.fits")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	j, err := rig.Peer("rig").SubmitJob(ctx, jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "work", SourcePath: src, DestPath: dst, LimitBps: 1 << 20,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(j.RequestedBy, "local:") {
		t.Fatalf("job requested by %q, want local:<user>", j.RequestedBy)
	}
	waitProgress(t, rig, j.ID)

	rig.Stop()
	rig.Start()

	done, err := rig.Peer("rig").WaitJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != jobs.StateDone {
		t.Fatalf("job ended %s: %s", done.State, done.Error)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(data) {
		t.Fatal("pulled file differs from the source")
	}
	// The resumed run continued the partial file rather than starting over:
	// the source saw a ranged read.
	if !auditHas(t, work.Cfg.DataDir, func(e audit.Event) bool {
		off, _ := e.Args["offset"].(string)
		return e.Action == "GET /v1/fs/file" && e.Peer == "rig" && off != "" && off != "0"
	}) {
		t.Fatal("resumed pull did not continue from the partial file")
	}
}

// waitProgress returns once the job has transferred some bytes.
func waitProgress(t *testing.T, n *testenv.Node, id string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		rc, err := n.Peer(n.Name).JobOutput(context.Background(), id, false)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(rc)
		for sc.Scan() {
			var rec struct {
				Event struct {
					BytesDone int64 `json:"bytes_done"`
				} `json:"event"`
			}
			if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Event.BytesDone > 0 {
				rc.Close()
				return
			}
		}
		rc.Close()
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("job made no progress")
}

func auditHas(t *testing.T, dataDir string, match func(audit.Event) bool) bool {
	return auditHasSince(t, dataDir, time.Time{}, match)
}

func auditHasSince(t *testing.T, dataDir string, since time.Time, match func(audit.Event) bool) bool {
	t.Helper()
	f, err := os.Open(filepath.Join(dataDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e audit.Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && !e.Time.Before(since) && match(e) {
			return true
		}
	}
	return false
}

func TestGroupRoutes(t *testing.T) {
	ns := testenv.Group(t, "rig", "work", "nas")
	rig, work := ns[0], ns[1]

	status := func(err error) (int, string) {
		var pe *peerapi.Error
		if !errors.As(err, &pe) {
			t.Fatalf("want a peer error, got %v", err)
		}
		return pe.Status, pe.Code
	}
	// Only a CA holder hands out codes; a holder does not silently leave its
	// own group.
	if s, c := status(work.LocalJSON(http.MethodPost, "/local/group/pair-code", struct{}{}, nil)); s != http.StatusForbidden || c != "forbidden" {
		t.Fatalf("pair-code on member: %d %s", s, c)
	}
	if s, c := status(rig.LocalJSON(http.MethodPost, "/local/group/join", map[string]any{"addr": work.Addr(), "code": "ABCDEFGH"}, nil)); s != http.StatusConflict || c != "exists" {
		t.Fatalf("join on CA holder: %d %s", s, c)
	}

	// An alias addresses the machine through the proxy.
	if err := rig.LocalJSON(http.MethodPost, "/local/peers/rename", map[string]any{"name": "work", "alias": "astro"}, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := rig.Peer("astro").Info(context.Background()); err != nil || info.Name != "work" {
		t.Fatalf("/m/astro: %+v %v", info, err)
	}

	// Promote makes work a second CA holder.
	if err := rig.LocalJSON(http.MethodPost, "/local/group/promote", map[string]any{"machine": "work"}, nil); err != nil {
		t.Fatal(err)
	}
	var self struct {
		Group struct {
			CAHolder bool `json:"ca_holder"`
		} `json:"group"`
	}
	if err := work.LocalJSON(http.MethodGet, "/local/self", nil, &self); err != nil || !self.Group.CAHolder {
		t.Fatalf("work after promote: %+v %v", self, err)
	}

	// Revoke is gossiped: work locks nas out at once, and rig stops using
	// the connection it already had open to nas.
	if _, err := rig.Peer("nas").Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := rig.LocalJSON(http.MethodPost, "/local/group/revoke", map[string]any{"machine": "nas"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, n := range []*testenv.Node{work, rig} {
		_, err := n.Peer("nas").Info(context.Background())
		if s, c := status(err); s != http.StatusBadGateway || c != "revoked" {
			t.Fatalf("%s -> revoked nas: %d %s", n.Name, s, c)
		}
	}
	var ms []struct {
		Name   string `json:"name"`
		Member bool   `json:"member"`
		Online bool   `json:"online"`
	}
	if err := rig.LocalJSON(http.MethodGet, "/local/machines", nil, &ms); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Name == "nas" && (m.Member || m.Online) {
			t.Fatalf("revoked nas listed as %+v", m)
		}
	}

	// Group changes are audited with the local caller, without the code.
	if !auditHas(t, rig.Cfg.DataDir, func(e audit.Event) bool {
		return e.Action == "POST /local/group/revoke" && strings.HasPrefix(e.Peer, "local:") && e.Args["machine"] == "nas" && e.Result == "200"
	}) {
		t.Fatal("revoke not audited")
	}
	if auditHas(t, rig.Cfg.DataDir, func(e audit.Event) bool { return e.Args["code"] == "ABCDEFGH" }) {
		t.Fatal("pairing code written to the audit log")
	}
}

// Any group change (create --force, rekey, join) closes an open pairing
// window: a code handed out under the old CA must not admit anyone.
func TestTrustChange_ClosesPairingWindow(t *testing.T) {
	host := testenv.StartNode(t, "rig")
	joiner := testenv.StartNode(t, "work")
	if err := host.LocalJSON(http.MethodPost, "/local/group/create", map[string]any{"name": "g"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func() error{
		func() error {
			return host.LocalJSON(http.MethodPost, "/local/group/rekey", struct{}{}, nil)
		},
		func() error {
			return host.LocalJSON(http.MethodPost, "/local/group/create", map[string]any{"name": "g2", "force": true}, nil)
		},
	} {
		var pc struct {
			Code string `json:"code"`
		}
		if err := host.LocalJSON(http.MethodPost, "/local/group/pair-code", struct{}{}, &pc); err != nil {
			t.Fatal(err)
		}
		if err := change(); err != nil {
			t.Fatal(err)
		}
		err := joiner.LocalJSON(http.MethodPost, "/local/group/join", map[string]any{"addr": host.Addr(), "code": pc.Code}, nil)
		var pe *peerapi.Error
		if !errors.As(err, &pe) || pe.Code != "forbidden" || !strings.Contains(pe.Message, "no pairing code") {
			t.Fatalf("join with a code from before the group change: %v", err)
		}
	}
}

// A pull job's source fingerprint decides which machine is read from; the
// name is only a label (it may be an alias the destination does not know).
func TestPullJob_SourceByFingerprint(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig, work := ns[0], ns[1]
	src := filepath.Join(work.Cfg.DataDir, "f.fits")
	if err := os.WriteFile(src, []byte("frame"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func(machine, fp string) *jobs.Job {
		t.Helper()
		j, err := rig.Peer("rig").SubmitJob(ctx, jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
			SourceMachine: machine, SourceFingerprint: fp, SourcePath: src, DestPath: filepath.Join(t.TempDir(), "f.fits"),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if j, err = rig.Peer("rig").WaitJob(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		return j
	}
	workFP := work.Svc.Trust().Fingerprint()
	if j := run("an-alias-rig-never-heard-of", workFP); j.State != jobs.StateDone {
		t.Fatalf("by fingerprint: %s %s", j.State, j.Error)
	}
	if j := run("work", ""); j.State != jobs.StateDone {
		t.Fatalf("by name (no fingerprint): %s %s", j.State, j.Error)
	}
	// A fingerprint nobody has never falls back to the name.
	if j := run("work", strings.Repeat("ab", 16)); j.State != jobs.StateFailed || !strings.Contains(j.Error, "unknown machine") {
		t.Fatalf("unknown fingerprint: %s %s", j.State, j.Error)
	}
	// This node's own fingerprint reads locally.
	local := filepath.Join(t.TempDir(), "local.fits")
	os.WriteFile(local, []byte("x"), 0o644)
	j, err := rig.Peer("rig").SubmitJob(ctx, jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "whatever", SourceFingerprint: rig.Svc.Trust().Fingerprint(), SourcePath: local, DestPath: filepath.Join(t.TempDir(), "copy.fits"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if j, err = rig.Peer("rig").WaitJob(ctx, j.ID); err != nil || j.State != jobs.StateDone {
		t.Fatalf("self by fingerprint: %+v %v", j, err)
	}
}
