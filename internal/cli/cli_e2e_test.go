package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/testenv"
)

func mustJSON(t *testing.T, s string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
}

func TestCLI_GroupAndMachines(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig := ns[0]
	out, errs, code := rig.RC("machines", "--json")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	var ms []map[string]any
	mustJSON(t, out, &ms)
	if len(ms) != 2 {
		t.Fatalf("machines = %v", ms)
	}
	for _, m := range ms {
		for _, k := range []string{"name", "alias", "fingerprint", "addr", "online", "version", "last_seen", "member"} {
			if _, ok := m[k]; !ok {
				t.Errorf("machine missing field %q: %v", k, m)
			}
		}
		if len(m) != 8 {
			t.Errorf("unexpected fields: %v", m)
		}
		if m["online"] != true || m["member"] != true {
			t.Errorf("want online member: %v", m)
		}
	}
	out, _, code = rig.RC("machines")
	if code != 0 || !strings.Contains(out, "work") || !strings.Contains(out, "rig") || !strings.Contains(out, "online") {
		t.Fatalf("table: code %d\n%s", code, out)
	}

	// rename shows up as alias
	if _, errs, code := rig.RC("rename", "work", "obs"); code != 0 {
		t.Fatalf("rename: %d %s", code, errs)
	}
	out, _, _ = rig.RC("machines", "--json")
	mustJSON(t, out, &ms)
	found := false
	for _, m := range ms {
		if m["name"] == "work" && m["alias"] == "obs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("alias not set: %s", out)
	}
	// aliases resolve in paths
	dir := t.TempDir()
	if _, errs, code := rig.RC("ls", "obs:"+dir); code != 0 {
		t.Fatalf("alias path: %d %s", code, errs)
	}
	if _, errs, code := ns[1].RC("ls", "rig:"+dir); code != 0 {
		t.Fatalf("code %d %s", code, errs)
	}
}

func TestCLI_GroupStatusPairAndJoinGuards(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig, wk := ns[0], ns[1]
	out, errs, code := rig.RC("group", "pair")
	if code != 0 {
		t.Fatalf("pair: %d %s", code, errs)
	}
	if !regexp.MustCompile(`[A-Z2-9]{4}-[A-Z2-9]{4}`).MatchString(out) || !strings.Contains(out, "expires") {
		t.Fatalf("pair output: %q", out)
	}
	if !strings.Contains(out, "rc group join "+rig.Addr()+" ") {
		t.Fatalf("pair output has no join command for %s: %q", rig.Addr(), out)
	}
	out, _, _ = rig.RC("group", "pair", "--json")
	var pc struct {
		Code    string    `json:"code"`
		Expires time.Time `json:"expires"`
	}
	mustJSON(t, out, &pc)
	if len(pc.Code) != 8 || !pc.Expires.After(time.Now()) {
		t.Fatalf("pair json: %s", out)
	}
	// a non-holder cannot pair
	if _, errs, code := wk.RC("group", "pair"); code != 1 || !strings.Contains(errs, "CA") {
		t.Fatalf("non-holder pair: %d %s", code, errs)
	}
	out, _, code = rig.RC("group", "status")
	if code != 0 || !strings.Contains(out, "test-group") {
		t.Fatalf("status: %d %s", code, out)
	}
	// join on a CA holder needs --force
	n3 := testenv.StartNode(t, "third")
	_, errs, code = rig.RC("group", "join", n3.Addr(), "ABCD-2345")
	if code != 1 || !strings.Contains(errs, "--force") {
		t.Fatalf("join guard: %d %s", code, errs)
	}
	// create on an existing group needs --force
	if _, errs, code := rig.RC("group", "create"); code != 1 || !strings.Contains(errs, "--force") {
		t.Fatalf("create guard: %d %s", code, errs)
	}
	// revoke / rekey need --yes
	for _, a := range [][]string{{"group", "revoke", "work"}, {"group", "rekey"}} {
		if _, errs, code := rig.RC(a...); code != 2 || !strings.Contains(errs, "--yes") {
			t.Fatalf("%v: %d %s", a, code, errs)
		}
	}
	// a fresh node joins with a code typed in grouped form, lower case
	out, _, _ = rig.RC("group", "pair", "--json")
	mustJSON(t, out, &pc)
	grouped := strings.ToLower(pc.Code[:4] + "-" + pc.Code[4:])
	if _, errs, code := n3.RC("group", "join", rig.Addr(), grouped); code != 0 {
		t.Fatalf("join: %d %s", code, errs)
	}
	if out, _, _ := n3.RC("group", "status", "--json"); !strings.Contains(out, `"member": true`) {
		t.Fatalf("n3 status: %s", out)
	}
	// revoke with --yes
	if _, _, code := rig.RC("group", "revoke", "nobody", "--yes"); code != 1 {
		t.Fatalf("revoke unknown: %d", code)
	}
}

func TestCLI_DisksAllMachines(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig := ns[0]
	out, errs, code := rig.RC("disks", "--json")
	if code != 0 {
		t.Fatalf("code %d %s", code, errs)
	}
	var rows []map[string]any
	mustJSON(t, out, &rows)
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r["machine"].(string)] = true
		for _, k := range []string{"machine", "root", "label", "type", "fs", "free", "total", "transferable"} {
			if _, ok := r[k]; !ok {
				t.Errorf("row missing %q: %v", k, r)
			}
		}
		if _, ok := r["total"].(float64); !ok {
			t.Errorf("total not a number: %v", r["total"])
		}
	}
	if !seen["rig"] || !seen["work"] {
		t.Fatalf("machines seen: %v", seen)
	}
	out, _, code = rig.RC("disks", "work")
	if code != 0 || !strings.Contains(out, "work") || !strings.Contains(out, "GB") && !strings.Contains(out, "TB") {
		t.Fatalf("disks work: %d\n%s", code, out)
	}
	// An unreachable machine is reported; the rest still print.
	ns[1].Stop()
	out, errs, code = rig.RC("disks", "--json")
	if code != 0 {
		t.Fatalf("partial disks: %d %s", code, errs)
	}
	mustJSON(t, out, &rows)
	for _, r := range rows {
		if r["machine"] != "rig" {
			t.Fatalf("unexpected row %v", r)
		}
	}
	// Directly asking for the stopped machine is exit 3.
	if _, errs, code := rig.RC("disks", "work"); code != 3 || !strings.Contains(errs, "work") {
		t.Fatalf("disks work offline: %d %s", code, errs)
	}
}

func TestCLI_LsFilters(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig := ns[0]
	dir := t.TempDir()
	write := func(rel, data string, age time.Duration) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		m := time.Now().Add(-age)
		if err := os.Chtimes(p, m, m); err != nil {
			t.Fatal(err)
		}
	}
	write("new.fits", "12345", time.Hour)
	write("old.fits", "1", 72*time.Hour)
	write("notes.txt", "x", time.Hour)
	write("sub/deep.fits", "abc", time.Hour)

	type entry struct {
		Name  string    `json:"name"`
		Path  string    `json:"path"`
		Size  int64     `json:"size"`
		Mtime time.Time `json:"mtime"`
		IsDir bool      `json:"is_dir"`
	}
	ls := func(args ...string) []entry {
		t.Helper()
		out, errs, code := rig.RC(append([]string{"ls", "--json"}, args...)...)
		if code != 0 {
			t.Fatalf("ls %v: %d %s", args, code, errs)
		}
		var es []entry
		mustJSON(t, out, &es)
		return es
	}
	names := func(es []entry) string {
		var n []string
		for _, e := range es {
			n = append(n, e.Name)
		}
		return strings.Join(n, ",")
	}
	// remote listing of another machine, non-recursive
	if got := names(ls("work:" + dir)); got != "new.fits,notes.txt,old.fits,sub" {
		t.Fatalf("plain: %s", got)
	}
	// bare path = local node
	if got := names(ls(dir)); got != "new.fits,notes.txt,old.fits,sub" {
		t.Fatalf("local: %s", got)
	}
	if got := names(ls("work:"+dir, "--glob", "*.fits")); got != "new.fits,old.fits" {
		t.Fatalf("glob: %s", got)
	}
	if got := names(ls("work:"+dir, "-r", "--glob", "*.fits", "--newer", "18h")); got != "new.fits,deep.fits" {
		t.Fatalf("recursive newer: %s", got)
	}
	es := ls("work:" + dir)
	if es[0].Size != 5 || !es[3].IsDir || es[0].Mtime.IsZero() {
		t.Fatalf("entries: %+v", es)
	}
	// relative local path is resolved against the CLI's cwd
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, dir)
	if err == nil {
		if got := names(ls(rel)); got != "new.fits,notes.txt,old.fits,sub" {
			t.Fatalf("relative: %s", got)
		}
	}
	// empty result is [] not null
	empty := t.TempDir()
	out, _, code := rig.RC("ls", "--json", "work:"+empty)
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("empty: %d %q", code, out)
	}
	// table output
	out, _, code = rig.RC("ls", "work:"+dir)
	if code != 0 || !strings.Contains(out, "new.fits") || !strings.Contains(out, "NAME") || !strings.Contains(out, "5 B") {
		t.Fatalf("table: %d\n%s", code, out)
	}
	// bad --newer is a usage error
	if _, _, code := rig.RC("ls", "work:"+dir, "--newer", "soon"); code != 2 {
		t.Fatalf("bad newer: %d", code)
	}
	// stat
	out, errs, code := rig.RC("stat", "--json", "work:"+filepath.Join(dir, "new.fits"))
	var e entry
	mustJSON(t, out, &e)
	if code != 0 || e.Size != 5 || e.Name != "new.fits" {
		t.Fatalf("stat: %d %s %s", code, out, errs)
	}
}

func TestCLI_MkdirMvRm(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig := ns[0]
	dir := t.TempDir()
	d := filepath.Join(dir, "a", "b")
	if _, errs, code := rig.RC("mkdir", "work:"+d); code != 0 {
		t.Fatalf("mkdir: %d %s", code, errs)
	}
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		t.Fatalf("not created: %v", err)
	}
	f := filepath.Join(dir, "f.txt")
	os.WriteFile(f, []byte("x"), 0o644)
	g := filepath.Join(dir, "g.txt")
	if _, errs, code := rig.RC("mv", "work:"+f, "work:"+g); code != 0 {
		t.Fatalf("mv: %d %s", code, errs)
	}
	if _, err := os.Stat(g); err != nil {
		t.Fatal(err)
	}
	// moving across machines is a usage error
	if _, errs, code := rig.RC("mv", "work:"+g, "rig:"+f); code != 2 || !strings.Contains(errs, "same machine") {
		t.Fatalf("cross mv: %d %s", code, errs)
	}
	if _, err := os.Stat(g); err != nil {
		t.Fatal("cross-machine mv must not touch the file")
	}
	// rm of a directory without -r fails; with -r and --yes works
	if _, _, code := rig.RC("rm", "--yes", "work:"+filepath.Join(dir, "a")); code == 0 {
		t.Fatal("rm dir without -r should fail")
	}
	if _, errs, code := rig.RC("rm", "-r", "--yes", "work:"+filepath.Join(dir, "a")); code != 0 {
		t.Fatalf("rm -r: %d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
		t.Fatal("dir still there")
	}
}

func TestCLI_RmRequiresYes(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	f := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errs, code := ns[0].RC("rm", "work:"+f)
	if code != 2 || !strings.Contains(errs, "--yes") {
		t.Fatalf("code %d: %s", code, errs)
	}
	if _, err := os.Stat(f); err != nil {
		t.Fatal("file was deleted")
	}
	if _, errs, code := ns[0].RC("rm", "--yes", "work:"+f); code != 0 {
		t.Fatalf("rm --yes: %d %s", code, errs)
	}
	if _, err := os.Stat(f); err == nil {
		t.Fatal("file not deleted")
	}
}

func TestCLI_UnknownMachineExit(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	_, errs, code := ns[0].RC("ls", "ghost:C:\\")
	if code != 1 || !strings.Contains(errs, "ghost") || !strings.Contains(errs, "rc machines") {
		t.Fatalf("code %d: %s", code, errs)
	}
	_, errs, code = ns[0].RC("disks", "ghost")
	if code != 1 || !strings.Contains(errs, "ghost") {
		t.Fatalf("disks: code %d: %s", code, errs)
	}
}

func TestCLI_OfflineMachineExit3(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	ns[1].Stop()
	_, errs, code := ns[0].RC("ls", "work:C:\\")
	if code != 3 || !strings.Contains(errs, "work") {
		t.Fatalf("code %d: %s", code, errs)
	}
	out, _, code := ns[0].RC("machines", "--json")
	if code != 0 || !strings.Contains(out, `"online": false`) {
		t.Fatalf("machines: %d %s", code, out)
	}
}

func TestCLI_NodeNotRunning(t *testing.T) {
	n := testenv.StartNode(t, "solo")
	n.Stop()
	_, errs, code := n.RC("machines")
	if code != 1 || !strings.Contains(errs, "isn't running on this PC") || !strings.Contains(errs, "rc service run") {
		t.Fatalf("code %d: %s", code, errs)
	}
}

func TestCLI_JSONErrorShape(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	out, errs, code := ns[0].RC("--json", "ls", "ghost:C:\\")
	if code != 1 || strings.TrimSpace(out) != "" {
		t.Fatalf("code %d out %q", code, out)
	}
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	mustJSON(t, errs, &e)
	if e.Error.Code != "unknown_machine" || !strings.Contains(e.Error.Message, "ghost") {
		t.Fatalf("error doc: %s", errs)
	}
	_, errs, code = ns[0].RC("--json", "rm", "work:C:\\x")
	mustJSON(t, errs, &e)
	if code != 2 || e.Error.Code != "usage" {
		t.Fatalf("usage doc: %d %s", code, errs)
	}
	ns[1].Stop()
	_, errs, code = ns[0].RC("--json", "ls", "work:C:\\")
	mustJSON(t, errs, &e)
	if code != 3 || e.Error.Code != "unreachable" {
		t.Fatalf("unreachable doc: %d %s", code, errs)
	}
}

func TestCLI_TimeoutIsUnreachableNotNodeDown(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	defer cli.SetDisksTimeout(-time.Nanosecond)() // already expired: a +1ns deadline races the clock tick
	_, errs, code := ns[0].RC("--json", "disks", "work")
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	mustJSON(t, errs, &e)
	if code != 3 || e.Error.Code != "unreachable" || !strings.Contains(e.Error.Message, "work") || strings.Contains(e.Error.Message, "isn't running") {
		t.Fatalf("code %d: %s", code, errs)
	}
	// all machines timing out: exit 3, still unreachable
	_, errs, code = ns[0].RC("--json", "disks")
	if code != 3 || strings.Contains(errs, "node_down") {
		t.Fatalf("all: %d %s", code, errs)
	}
}

func TestCLI_JSONStderrAlwaysJSON(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	// Every machine times out: each failure is a warning line, exit 3.
	defer cli.SetDisksTimeout(-time.Nanosecond)() // already expired: a +1ns deadline races the clock tick
	out, errs, code := ns[0].RC("--json", "disks")
	if code != 3 || strings.TrimSpace(out) != "" {
		t.Fatalf("code %d out %q %s", code, out, errs)
	}
	lines := strings.Split(strings.TrimSpace(errs), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("expected a warning on stderr")
	}
	for _, l := range lines {
		var w struct {
			Warning *struct{ Code, Message string } `json:"warning"`
			Error   *struct{ Code, Message string } `json:"error"`
		}
		mustJSON(t, l, &w)
		if w.Warning == nil && w.Error == nil {
			t.Fatalf("neither warning nor error: %s", l)
		}
	}
	for _, args := range [][]string{{"--json", "nosuchcmd"}, {"nosuchcmd", "--json"}, {"--json", "--nosuchflag"}} {
		_, errs, code = ns[0].RC(args...)
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		mustJSON(t, errs, &e)
		if code != 2 || e.Error.Code != "usage" {
			t.Fatalf("%v: %d %s", args, code, errs)
		}
	}
}

// A PC reinstalled with a new key under the same name is refused until the
// host forgets the old entry; then it joins normally.
func TestCLI_ForgetLetsReinstalledMachineRejoin(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig, oldWork := ns[0], ns[1]
	oldWork.Stop()
	work := testenv.StartNode(t, "work") // same name, new identity

	code := func() string {
		t.Helper()
		var pc struct {
			Code string `json:"code"`
		}
		out, errs, c := rig.RC("group", "pair", "--json")
		if c != 0 {
			t.Fatalf("pair: %d %s", c, errs)
		}
		mustJSON(t, out, &pc)
		return pc.Code
	}
	_, errs, c := work.RC("group", "join", rig.Addr(), code())
	if c == 0 || !strings.Contains(errs, "rc forget work") {
		t.Fatalf("join over a known name: %d %s", c, errs)
	}
	if _, errs, c := rig.RC("forget", "work"); c != 2 || !strings.Contains(errs, "--yes") {
		t.Fatalf("forget without --yes: %d %s", c, errs)
	}
	if out, errs, c := rig.RC("forget", "work", "--yes"); c != 0 || !strings.Contains(out, "work") {
		t.Fatalf("forget: %d %s %s", c, out, errs)
	}
	if _, errs, c := rig.RC("forget", "work", "--yes"); c != 1 || !strings.Contains(errs, "unknown machine") {
		t.Fatalf("forget again: %d %s", c, errs)
	}
	if _, errs, c := rig.RC("forget", "rig", "--yes"); c != 1 || !strings.Contains(errs, "this PC") {
		t.Fatalf("forget self: %d %s", c, errs)
	}
	if _, errs, c := work.RC("group", "join", rig.Addr(), code()); c != 0 {
		t.Fatalf("join after forget: %d %s", c, errs)
	}
	out, _, _ := rig.RC("machines", "--json")
	var ms []map[string]any
	mustJSON(t, out, &ms)
	found := false
	for _, m := range ms {
		if m["name"] == "work" {
			found = m["fingerprint"] == work.Svc.Trust().Fingerprint()
		}
	}
	if !found {
		t.Fatalf("rig does not list the new work: %s", out)
	}
	if !auditHasAction(t, rig, "POST /local/peers/forget") {
		t.Fatal("forget not audited")
	}
}

// auditHasAction reports whether n's audit log records action.
func auditHasAction(t *testing.T, n *testenv.Node, action string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(n.Cfg.DataDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		var e struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(l), &e) == nil && e.Action == action {
			return true
		}
	}
	return false
}

// With discovery off and no `rc add`, the host still learns where the joiner
// listens: the joiner sends its port and the host proves the address.
func TestCLI_HostLearnsJoinerAddress(t *testing.T) {
	rig := testenv.StartNode(t, "rig")
	work := testenv.StartNode(t, "work")
	if _, errs, c := rig.RC("group", "create"); c != 0 {
		t.Fatalf("create: %d %s", c, errs)
	}
	out, _, _ := rig.RC("group", "pair", "--json")
	var pc struct {
		Code string `json:"code"`
	}
	mustJSON(t, out, &pc)
	if _, errs, c := work.RC("group", "join", rig.Addr(), pc.Code); c != 0 {
		t.Fatalf("join: %d %s", c, errs)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "light.fits"), []byte("x"), 0o644)
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, errs, c := rig.RC("ls", "work:"+dir)
		if c == 0 && strings.Contains(out, "light.fits") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("host cannot reach the joiner: %d %s %s", c, out, errs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, _, _ = rig.RC("machines", "--json")
	if !strings.Contains(out, `"addr": "`+work.Addr()+`"`) {
		t.Fatalf("registry address: %s", out)
	}
}

// A promoted machine keeps a copy of the CA key, so revoking it is not final
// until the group is rekeyed: rc group revoke says so and wants an explicit
// acknowledgement.
func TestCLI_RevokeCAHolderNeedsRekeyAck(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig := ns[0]
	if _, errs, c := rig.RC("group", "promote", "work"); c != 0 {
		t.Fatalf("promote: %d %s", c, errs)
	}
	_, errs, c := rig.RC("group", "revoke", "work", "--yes")
	if c != 1 || !strings.Contains(errs, "--rekey-ack") || !strings.Contains(errs, "rc group rekey") {
		t.Fatalf("revoke CA holder without ack: %d %s", c, errs)
	}
	if _, err := rig.Peer("work").Info(context.Background()); err != nil {
		t.Fatalf("work was revoked anyway: %v", err)
	}
	out, errs, c := rig.RC("group", "revoke", "work", "--yes", "--rekey-ack")
	if c != 0 || !strings.Contains(out+errs, "rc group rekey") {
		t.Fatalf("revoke with ack: %d %s %s", c, out, errs)
	}
	if _, err := rig.Peer("work").Info(context.Background()); err == nil {
		t.Fatal("work still reachable after revoke")
	}
}
