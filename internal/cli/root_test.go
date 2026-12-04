package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestExecute_Help(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Execute([]string{"--help"}, &out, &errb); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "--json") {
		t.Fatalf("help missing --json: %s", out.String())
	}
}

func TestExecute_BadFlag(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Execute([]string{"--nope"}, &out, &errb); code == 0 {
		t.Fatal("expected nonzero")
	}
}
