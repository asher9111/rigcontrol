//go:build windows

// Command rcsetup is RigControl Setup (RigControl-Setup-<version>.exe); see
// internal/setup. Its resources (rsrc_windows_amd64.syso) make Windows ask
// for administrator rights when it starts.
package main

import (
	"io/fs"
	"os"
	"os/signal"

	"rigcontrol/internal/setup"
)

// version is set with -ldflags "-X main.version=x.y.z" (build.ps1).
var version = "dev"

func main() {
	// Ctrl+C reaches rc.exe on the same console; the setup itself carries on,
	// so it still deletes its temp folder. (signal.Ignore would not do: on
	// Windows an ignored Ctrl+C ends the process.)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	go func() {
		for range c {
		}
	}()
	payload, err := fs.Sub(payloadFS, "payload")
	if err != nil {
		panic(err) // the embedded folder always exists
	}
	os.Exit(setup.Run(os.Args[1:], setup.NewSystem(payload, version)))
}
