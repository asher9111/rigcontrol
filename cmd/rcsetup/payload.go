package main

import "embed"

// payloadFS holds payload/rc.exe and payload/rc-viewer.exe, put there by
// build.ps1. Without them only payload/README.txt is embedded, so the
// package still builds and vets; the setup then says to run build.ps1.
//
//go:embed payload
var payloadFS embed.FS
