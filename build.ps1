# Builds rc.exe, rc-viewer.exe (the GUI-subsystem viewer) and
# RigControl-Setup-<version>.exe (both embedded; console subsystem, so it
# shows the install's output) into this folder.
# Usage: .\build.ps1 [-Version 0.3.0]
param([string]$Version = "dev")

$ErrorActionPreference = "Stop"
Set-Location -LiteralPath $PSScriptRoot

$ver = "-X rigcontrol/internal/peerapi.Version=$Version"

& go build -ldflags $ver -o rc.exe ./cmd/rc
if ($LASTEXITCODE -ne 0) { throw "go build rc.exe failed (exit $LASTEXITCODE)" }

& go build -ldflags "$ver -H=windowsgui" -o rc-viewer.exe ./cmd/rcviewer
if ($LASTEXITCODE -ne 0) { throw "go build rc-viewer.exe failed (exit $LASTEXITCODE)" }

# The setup embeds the two programs from cmd\rcsetup\payload (not committed).
$payload = Join-Path $PSScriptRoot "cmd\rcsetup\payload"
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "rc.exe"), (Join-Path $PSScriptRoot "rc-viewer.exe") -Destination $payload -Force

$setup = "RigControl-Setup-$Version.exe"
& go build -ldflags "$ver -X main.version=$Version" -o $setup ./cmd/rcsetup
if ($LASTEXITCODE -ne 0) { throw "go build $setup failed (exit $LASTEXITCODE)" }

Write-Host "built (version $Version):"
Write-Host ("  " + (Join-Path $PSScriptRoot "rc.exe"))
Write-Host ("  " + (Join-Path $PSScriptRoot "rc-viewer.exe"))
Write-Host ("  " + (Join-Path $PSScriptRoot $setup) + "   <- copy this to a PC and double-click it")
