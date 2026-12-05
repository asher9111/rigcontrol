@echo off
rem RigControl: install or update the service from the rc.exe next to this file.
rem Asks for administrator rights if it was not started as administrator.
net session >nul 2>&1
if %errorlevel% neq 0 (
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
    exit /b
)
cd /d "%~dp0"
"%~dp0rc.exe" service install
echo.
pause
