build.ps1 copies rc.exe and rc-viewer.exe here before it builds
RigControl-Setup-<version>.exe, which embeds them. The exes are not committed
(.gitignore); this file keeps the folder, so `go build ./...` and
`go vet ./...` work without them.
