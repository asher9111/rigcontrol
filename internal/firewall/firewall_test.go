package firewall

import (
	"bytes"
	"strings"
	"testing"
)

type fake struct {
	existing map[string]bool
	addCode  int
	addOut   string
	calls    [][]string
}

func (f *fake) install(t *testing.T) {
	oldRun, oldSup, oldEl := run, supported, elevated
	t.Cleanup(func() { run, supported, elevated = oldRun, oldSup, oldEl })
	elevated = func() bool { return true }
	supported = true
	run = func(name string, args ...string) ([]byte, int, error) {
		f.calls = append(f.calls, append([]string{name}, args...))
		if args[2] == "show" {
			if f.existing[strings.TrimPrefix(args[4], "name=")] {
				return []byte("Rule Name: x"), 0, nil
			}
			return []byte("No rules match the specified criteria."), 1, nil
		}
		return []byte(f.addOut), f.addCode, nil
	}
}

func (f *fake) adds() [][]string {
	var a [][]string
	for _, c := range f.calls {
		if c[3] == "add" {
			a = append(a, c)
		}
	}
	return a
}

func (f *fake) sets() [][]string {
	var a [][]string
	for _, c := range f.calls {
		if c[3] == "set" {
			a = append(a, c)
		}
	}
	return a
}

// Rules from before 0.3.4 were Private-only: existing rules are set to every
// network type (local subnet only), quietly.
func TestEnsureWidensExistingRules(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl TCP 47800": true, "RigControl UDP 47801": true}}
	f.install(t)
	var out, errb bytes.Buffer
	Ensure(47800, 47801, &out, &errb)
	if len(f.adds()) != 0 || out.Len() != 0 || errb.Len() != 0 {
		t.Fatalf("adds=%v out=%q err=%q", f.adds(), out.String(), errb.String())
	}
	want := [][]string{
		{"netsh", "advfirewall", "firewall", "set", "rule", "name=RigControl TCP 47800", "new", "profile=any", "remoteip=localsubnet"},
		{"netsh", "advfirewall", "firewall", "set", "rule", "name=RigControl UDP 47801", "new", "profile=any", "remoteip=localsubnet"},
	}
	got := f.sets()
	if len(got) != len(want) {
		t.Fatalf("sets = %q", got)
	}
	for i := range want {
		if strings.Join(got[i], "|") != strings.Join(want[i], "|") {
			t.Fatalf("set %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestEnsureWidenFailureWarns(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl TCP 47800": true}, addCode: 1, addOut: "boom"}
	f.install(t)
	var out, errb bytes.Buffer
	Ensure(47800, 0, &out, &errb)
	if !strings.Contains(errb.String(), "cannot update rule RigControl TCP 47800") || !strings.Contains(errb.String(), "boom") || out.Len() != 0 {
		t.Fatalf("out=%q err=%q", out.String(), errb.String())
	}
}

func TestEnsureAddsMissingRules(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl UDP 47801": true}}
	f.install(t)
	var out, errb bytes.Buffer
	Ensure(47800, 47801, &out, &errb)
	want := []string{"netsh", "advfirewall", "firewall", "add", "rule", "name=RigControl TCP 47800",
		"dir=in", "action=allow", "protocol=TCP", "localport=47800", "profile=any", "remoteip=localsubnet"}
	adds := f.adds()
	if len(adds) != 1 || strings.Join(adds[0], "|") != strings.Join(want, "|") {
		t.Fatalf("adds = %v", adds)
	}
	if out.String() != "firewall: added rule RigControl TCP 47800 (all networks, local subnet only)\n" || errb.Len() != 0 {
		t.Fatalf("out=%q err=%q", out.String(), errb.String())
	}
}

func TestEnsureAccessDeniedWarns(t *testing.T) {
	f := &fake{existing: map[string]bool{}, addCode: 1, addOut: "The requested operation requires elevation (Run as administrator)."}
	f.install(t)
	var out, errb bytes.Buffer
	Ensure(47800, 47801, &out, &errb)
	if out.Len() != 0 {
		t.Fatalf("out=%q", out.String())
	}
	for _, s := range []string{"rule for TCP 47800 is missing", "rule for UDP 47801 is missing", "isn't running as administrator"} {
		if !strings.Contains(errb.String(), s) {
			t.Fatalf("stderr %q lacks %q", errb.String(), s)
		}
	}
}

func TestEnsureOtherFailurePrintsError(t *testing.T) {
	f := &fake{existing: map[string]bool{}, addCode: 1, addOut: "boom"}
	f.install(t)
	var out, errb bytes.Buffer
	Ensure(47800, 0, &out, &errb)
	if !strings.Contains(errb.String(), "boom") || strings.Contains(errb.String(), "administrator") {
		t.Fatalf("err=%q", errb.String())
	}
}

func TestEnsureDiscoveryPortZeroOnlyTCP(t *testing.T) {
	f := &fake{existing: map[string]bool{}}
	f.install(t)
	var out, errb bytes.Buffer
	Ensure(47800, 0, &out, &errb)
	if len(f.adds()) != 1 || !strings.Contains(strings.Join(f.adds()[0], " "), "protocol=TCP") {
		t.Fatalf("adds=%v", f.adds())
	}
}

func TestEnsureUnsupportedDoesNothing(t *testing.T) {
	f := &fake{}
	f.install(t)
	supported = false
	Ensure(47800, 47801, &bytes.Buffer{}, &bytes.Buffer{})
	if len(f.calls) != 0 {
		t.Fatalf("calls=%v", f.calls)
	}
}

func TestEnsurePortZeroDoesNothing(t *testing.T) {
	f := &fake{}
	f.install(t)
	Ensure(0, 0, &bytes.Buffer{}, &bytes.Buffer{})
	if len(f.calls) != 0 {
		t.Fatalf("calls=%v", f.calls)
	}
}

func TestEnsureNotElevatedSkipsAdd(t *testing.T) {
	f := &fake{existing: map[string]bool{}}
	f.install(t)
	elevated = func() bool { return false }
	var out, errb bytes.Buffer
	Ensure(47800, 47801, &out, &errb)
	if len(f.adds()) != 0 || out.Len() != 0 {
		t.Fatalf("adds=%v out=%q", f.adds(), out.String())
	}
	if !strings.Contains(errb.String(), "rule for TCP 47800 is missing") || !strings.Contains(errb.String(), "UDP 47801") {
		t.Fatalf("err=%q", errb.String())
	}
}

func TestEnsureNotElevatedExistingRuleSilent(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl TCP 47800": true}}
	f.install(t)
	elevated = func() bool { return false }
	var errb bytes.Buffer
	Ensure(47800, 0, &bytes.Buffer{}, &errb)
	if errb.Len() != 0 || len(f.sets()) != 0 {
		t.Fatalf("err=%q sets=%q", errb.String(), f.sets())
	}
}

func (f *fake) deletes() [][]string {
	var d [][]string
	for _, c := range f.calls {
		if c[3] == "delete" {
			d = append(d, c)
		}
	}
	return d
}

func TestRemoveDeletesOnlyOurExistingRules(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl TCP 47800": true, "RigControl UDP 47801": true}}
	f.install(t)
	if err := Remove(47800, 47801); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"netsh", "advfirewall", "firewall", "delete", "rule", "name=RigControl TCP 47800"},
		{"netsh", "advfirewall", "firewall", "delete", "rule", "name=RigControl UDP 47801"},
	}
	got := f.deletes()
	if len(got) != len(want) {
		t.Fatalf("deletes = %q", got)
	}
	for i := range want {
		if strings.Join(got[i], "|") != strings.Join(want[i], "|") {
			t.Fatalf("delete %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestRemoveMissingRulesIsNoop(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl UDP 47801": true}}
	f.install(t)
	if err := Remove(47800, 0); err != nil {
		t.Fatal(err)
	}
	if len(f.deletes()) != 0 {
		t.Fatalf("deletes = %q", f.deletes())
	}
}

func TestRemoveFailureIsAnError(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl TCP 47800": true}, addCode: 1, addOut: "boom"}
	f.install(t)
	err := Remove(47800, 0)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "RigControl TCP 47800") {
		t.Fatalf("err = %v", err)
	}
}

func TestPresent(t *testing.T) {
	f := &fake{existing: map[string]bool{"RigControl TCP 47800": true}}
	f.install(t)
	if !Present(47800, 0) {
		t.Fatal("TCP rule present, no discovery port: want true")
	}
	if Present(47800, 47801) {
		t.Fatal("UDP rule missing: want false")
	}
	if len(f.adds()) != 0 || len(f.deletes()) != 0 {
		t.Fatalf("calls = %q", f.calls)
	}
	supported = false
	if Present(47800, 0) {
		t.Fatal("unsupported: want false")
	}
}
