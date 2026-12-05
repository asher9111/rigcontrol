# Regenerates the Windows resource objects (rsrc_windows_amd64.syso) of
# rc.exe, rc-viewer.exe and RigControl Setup from cmd\<name>\<name>.rc
# (icon, manifest, version information). Run it by hand after changing a .rc,
# a .manifest or assets\rigcontrol.ico; the .syso files are committed, so
# build.ps1 needs no GCC.
#
# Needs windres from MinGW binutils (with its gcc, used as the preprocessor),
# on the PATH or given with -Windres:
#   powershell -File tools\resources.ps1 [-Windres C:\path\to\windres.exe]
param([string]$Windres = "windres")

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot

$cmd = Get-Command $Windres -ErrorAction SilentlyContinue
if (-not $cmd) { throw "windres not found: put MinGW's bin folder on the PATH or pass -Windres <path>" }
# windres runs gcc -E from its own folder.
$env:PATH = (Split-Path -Parent $cmd.Source) + ";" + $env:PATH

foreach ($name in "rc", "rcviewer", "rcsetup") {
    $dir = Join-Path $root "cmd\$name"
    Push-Location -LiteralPath $dir
    try {
        & $cmd.Source --target=pe-x86-64 -O coff -i "$name.rc" -o "rsrc_windows_amd64.syso"
        if ($LASTEXITCODE -ne 0) { throw "windres $name.rc failed (exit $LASTEXITCODE)" }
    } finally {
        Pop-Location
    }
    Write-Host ("  " + (Join-Path $dir "rsrc_windows_amd64.syso"))
}
