package cli

import (
	"bytes"
	"errors"
	"fmt"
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
	if code := Execute([]string{"--nope"}, &out, &errb); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
}

func TestExecute_UnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Execute([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
}

func TestExitCodeFor(t *testing.T) {
	if exitCodeFor(errors.New("x")) != 1 {
		t.Fatal("plain error should be 1")
	}
	if exitCodeFor(fmt.Errorf("w: %w", WithCode(ExitUnreachable, errors.New("x")))) != 3 {
		t.Fatal("wrapped coded error should be 3")
	}
}
