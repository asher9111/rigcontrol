package cli

import (
	"bytes"
	"errors"
	"io/fs"
	"net/url"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"rigcontrol/internal/config"
	"rigcontrol/internal/localapi"
)

func TestLoadConfig_AccessDeniedFallsBackToDefaults(t *testing.T) {
	old, oldW := readConfig, warnOut
	var buf bytes.Buffer
	readConfig = func(string) (config.Config, error) {
		return config.Config{}, &fs.PathError{Op: "open", Path: "config.json", Err: fs.ErrPermission}
	}
	warnOut = &buf
	t.Cleanup(func() { readConfig, warnOut = old, oldW })

	cfg, err := loadConfig(&Options{DataDir: `C:\data`, JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != `C:\data` || cfg.Pipe != config.Default().Pipe {
		t.Fatalf("cfg = %+v", cfg)
	}
	if n := strings.Count(buf.String(), "config_unreadable"); n != 1 {
		t.Fatalf("warnings = %q", buf.String())
	}
}

func TestMapErr_UntrustedPipe(t *testing.T) {
	err := mapErr(&url.Error{Op: "Get", URL: "http://local/x", Err: localapi.ErrUntrustedServer}, "")
	var ce *CodedError
	if !errors.As(err, &ce) || ce.Code != ExitError {
		t.Fatalf("err = %#v", err)
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != "untrusted_pipe" ||
		ae.Msg != "something else is using RigControl's pipe name — refusing to talk to it" {
		t.Fatalf("api error = %#v", ae)
	}
}

func TestNodeDownMsg(t *testing.T) {
	want := "RigControl isn't running on this PC \u2014 check `rc service status`; if it isn't installed, run `rc service install` in an admin console (or `rc service run` to try it without installing)"
	if nodeDownMsg != want {
		t.Fatalf("nodeDownMsg = %q", nodeDownMsg)
	}
}

func TestMapErr_PipeAccessDenied(t *testing.T) {
	cases := map[string]error{"permission": &fs.PathError{Op: "open", Path: "pipe", Err: fs.ErrPermission}}
	if runtime.GOOS == "windows" {
		cases["ERROR_ACCESS_DENIED"] = syscall.Errno(5)
	}
	for name, cause := range cases {
		err := mapErr(&pipeDialError{cause}, "")
		var ce *CodedError
		var ae *apiError
		if !errors.As(err, &ce) || ce.Code != ExitError || !errors.As(err, &ae) || ae.Code != "access_denied" || ae.Msg != accessDeniedMsg {
			t.Errorf("%s: got %v, want exit 1 access_denied", name, err)
		}
	}
	err := mapErr(&pipeDialError{errors.New("file not found")}, "")
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != "node_down" {
		t.Errorf("other dial errors stay node_down: %v", err)
	}
}
