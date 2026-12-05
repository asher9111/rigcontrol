//go:build windows

// Command rcviewer is the RigControl viewer: a WebView2 window on a loopback
// page served by this process.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"rigcontrol/internal/viewer"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	fs := flag.NewFlagSet("rc-viewer", flag.ContinueOnError)
	session := fs.String("session", "", "open a session window for this machine")
	viewOnly := fs.Bool("view-only", false, "start the session window in View only mode")
	files := fs.Bool("files", false, "open the files window")
	dataDir := fs.String("data-dir", "", "RigControl data directory")
	pipe := fs.String("pipe", "", "control pipe name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *session != "" && *files {
		fmt.Fprintln(os.Stderr, "use --session or --files, not both")
		return 2
	}
	if *viewOnly && *session == "" {
		fmt.Fprintln(os.Stderr, "--view-only needs --session")
		return 2
	}
	kind, title, path, w, h := "main", "RigControl", "/", 1000, 700
	switch {
	case *session != "":
		mode := "control"
		if *viewOnly {
			mode = "view"
		}
		kind, title, path, w, h = "session", *session+" — RigControl", "/session.html?m="+urlEscape(*session)+"&mode="+mode, 1280, 800
	case *files:
		kind, title, path, w, h = "files", "Files — RigControl", "/files.html", 1000, 700
	}

	cfg, _, err := viewer.LoadConfig(*dataDir, *pipe)
	if err != nil {
		viewer.ShowError("RigControl Viewer", "config: "+err.Error())
		return 1
	}
	settings, err := viewer.LoadSettings(viewer.DefaultSettingsPath())
	if err != nil {
		viewer.ShowError("RigControl Viewer", "settings: "+err.Error())
		return 1
	}
	if r, ok := settings.Snapshot().Windows[kind]; ok && r.W > 0 && r.H > 0 {
		w, h = clamp(r.W, 400, 7680), clamp(r.H, 300, 4320)
	}
	srv, err := viewer.NewServer(viewer.Options{Cfg: cfg, Settings: settings})
	if err != nil {
		viewer.ShowError("RigControl Viewer", err.Error())
		return 1
	}
	defer srv.Close()
	start, err := srv.Start()
	if err != nil {
		viewer.ShowError("RigControl Viewer", err.Error())
		return 1
	}
	// start is "http://127.0.0.1:<port>/?t=<token>": keep the token, change the path.
	start = replacePath(start, path)
	if err := viewer.NewWindow().Run(start, title, w, h); err != nil {
		if errors.Is(err, viewer.ErrNoRuntime) {
			viewer.ShowError("RigControl Viewer", viewer.MissingRuntimeMsg)
		} else {
			viewer.ShowError("RigControl Viewer", err.Error())
		}
		return 1
	}
	return 0
}

func clamp(v, lo, hi int) int { return min(max(v, lo), hi) }
