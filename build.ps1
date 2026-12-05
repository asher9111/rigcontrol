# Builds rc.exe and rc-viewer.exe (the GUI-subsystem viewer) into this folder.
# Usage: .\build.ps1 [-Version 0.3.0]
param([string]$Version = "dev")

$ErrorActionPreference = "Stop"
Set-Location -LiteralPath $PSScriptRoot

$ver = "-X rigcontrol/internal/peerapi.Version=$Version"

& go build -ldflags $ver -o rc.exe ./cmd/rc
if ($LASTEXITCODE -ne 0) { throw "go build rc.exe failed (exit $LASTEXITCODE)" }

& go build -ldflags "$ver -H=windowsgui" -o rc-viewer.exe ./cmd/rcviewer
if ($LASTEXITCODE -ne 0) { throw "go build rc-viewer.exe failed (exit $LASTEXITCODE)" }

Write-Host "built (version $Version):"
Write-Host ("  " + (Join-Path $PSScriptRoot "rc.exe"))
Write-Host ("  " + (Join-Path $PSScriptRoot "rc-viewer.exe"))
