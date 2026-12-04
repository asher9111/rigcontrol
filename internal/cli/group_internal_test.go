package cli

import (
	"strings"
	"testing"
)

func TestJoinHints(t *testing.T) {
	got := joinHints([]string{"192.168.1.20:47800", "10.0.0.5:47800"}, "ABCD-2345")
	for _, want := range []string{"rc group join 192.168.1.20:47800 ABCD-2345\n", "rc group join 10.0.0.5:47800 ABCD-2345\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if got := joinHints([]string{"192.168.1.20:47800"}, "ABCD-2345"); got != "on the other PC run: rc group join 192.168.1.20:47800 ABCD-2345\n" {
		t.Errorf("one address: %q", got)
	}
	if got := joinHints(nil, "ABCD-2345"); !strings.Contains(got, "<this PC's IP address> ABCD-2345") {
		t.Errorf("no address: %q", got)
	}
}
