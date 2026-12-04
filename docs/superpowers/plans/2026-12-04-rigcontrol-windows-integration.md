# RigControl — Plan 2 of 3: Windows Integration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Turn the console node into a real Windows remote-control service: installed once with admin rights, starts at boot, locks down its keys, lets the owner (and Claude) see the rig's screen, click and type, run programs as the logged-in user, list/kill processes, reboot, and update every PC remotely.

**Architecture:** `rc service install` copies `rc.exe` to `C:\Program Files\RigControl`, registers the `RigControl` LocalSystem service (auto-start, restart on failure), secures the data folder, adds firewall rules and puts `rc` on PATH. In service mode the node spawns `rc agent` into the active console session with a SYSTEM token (so it can see the logon screen and UAC prompts); the agent does screen capture and input over a SYSTEM-only pipe. Programs "as the user" are started directly by the service with the user's session token. Everything is reached through new member-only peer routes, so it works across the group exactly like files and jobs do.

**Tech Stack:** Go 1.27, `golang.org/x/sys/windows` (+ `svc`, `svc/mgr`, `registry`), stdlib `image/png`, existing `go-winio`, `cobra`.

**Spec:** `docs/specs/2026-12-04-rigcontrol-design.md` (§2 goals, §5 architecture, §6.3 CLI). Plan 1 follow-ups: `docs/superpowers/plans/2026-12-04-plan1-followups.md`.

## Global Constraints

- **Tests must never:** install or start services, write the registry or system PATH, change the firewall, reboot/shutdown/log off, inject mouse or keyboard input, or bind a non-loopback address. Anything that would is behind an injectable interface and tested with a fake. Real-desktop tests (screenshot) run only with `RC_DESKTOP_TESTS=1`; real admin tests (install into a temp service name) only with `RC_ADMIN_TESTS=1`. Neither is set in normal runs.
- Windows-only code in `*_windows.go`; `GOOS=linux go build ./...` and the portability test stay green (other-OS stubs return `ErrUnsupported`).
- Service name `RigControl`, display name `RigControl`, account LocalSystem, start type automatic, recovery: restart after 5 s, three times. Install dir `C:\Program Files\RigControl\rc.exe`.
- All new peer routes are member-only (`Server.Member`) and audited. Typed text (`rc type`) is never written to the audit log — only its length.
- `screenshot` and `click`/`move`/`scroll` use the same coordinates: physical pixels of the virtual desktop (all monitors), origin at the virtual desktop's top-left.
- Destructive commands require `--yes`: `kill`, `power`. Without it: exit 2, nothing happens.
- `exec --as user` (default) runs in the logged-in user's session; if nobody is logged in it fails with code `no_user_session` (exit 1) and suggests `--as system`. In foreground mode (`rc service run` in a console) both `--as` values run as the console's account, unchanged from Plan 1.
- Exit codes and `--json` conventions are unchanged from Plan 1 (0/1/2/3/4; stdout only JSON under `--json`).
- Every change to the PC that setup needs is done by the program itself (installer or service start), never left as a manual README step (owner requirement).

## Decisions made in this plan (for the owner to check)

- P2-1: `rc ps` shows cumulative CPU seconds, not a live percentage (one quick sample instead of waiting).
- P2-2: screenshots use GDI capture; the faster DXGI capture comes with the live viewer in Plan 3.
- P2-3: `kill` and `power` always need `--yes`.
- P2-4: "run as the logged-in user" is done by the service with the user's session token; the session agent only handles screen and input.
- P2-5: `config.json` stays readable by local users (it has no secrets) so a normal console can find the pipe; everything else in the data folder is SYSTEM/Administrators only.
- P2-6: text sent with `rc type` is never stored in the audit log, only its length (it may be a password).
- P2-7: install location `C:\Program Files\RigControl`, added to the system PATH so `rc` works in any console.
- P2-8: Ctrl+Alt+Del from remote is left to Plan 3 (needs a Windows policy change and belongs to the viewer).

## Review Focus

1. **The rig rebooted and nobody is logged in** → `rc screenshot astrorig` shows the logon screen (agent on the secure desktop), `rc exec astrorig -- …` fails with `no_user_session` and a hint, `rc exec --as system` works. Tests: Task 6 `TestUserToken_NoSession`, Task 9 `TestSupervisor_NoUserSessionStillSpawnsAgent`, Task 7 `TestExecAsUser_NoSessionError`.
2. **A pushed update doesn't start** → the helper restores the previous `rc.exe` and the service is running the old version within 60 s. Test: Task 13 `TestSwap_RollsBackWhenNewVersionFailsHealthCheck`.
3. **High-DPI, multi-monitor rig (4K at 150 % next to 1080p)** → a pixel located in a screenshot is clicked exactly. Test: Task 1 `TestToAbsoluteInput_MultiMonitorNegativeOrigin` and `TestScreenshotAndClickShareCoordinates`.
4. **Owner uses a normal (non-elevated) console after install** → `rc machines` works (pipe ACL contains the installing user's SID; `config.json` readable), while the key files are not readable by other users. Tests: Task 10 `TestDataDirSDDL`, `TestLoadConfig_AccessDeniedFallsBackToDefaults`, Task 11 `TestInstall_RecordsInstallingUserSID`.
5. **`rc service install` run again (upgrade, or over a running console node)** → stops the old service, replaces the exe, keeps the data folder and group membership, starts again. Test: Task 11 `TestInstall_Idempotent`.

---

## File Structure

```
internal/desktop/desktop.go            Desktop interface, Monitor, InputEvent, errors
internal/desktop/keys.go               "ctrl+s" / "enter" / "f5" parser → virtual-key sequence (portable)
internal/desktop/coords.go             virtual-desktop ↔ SendInput absolute mapping (portable)
internal/desktop/local_windows.go      GDI capture + SendInput, input-desktop switching (in-process impl)
internal/desktop/local_other.go        ErrUnsupported stub
internal/desktop/agent.go              AgentServer (HTTP over a pipe) + AgentClient (implements Desktop)
internal/sysinfo/sysinfo.go            Info, Process types; System interface
internal/sysinfo/sysinfo_windows.go    info, ps, kill via x/sys/windows
internal/sysinfo/sysinfo_other.go      stub
internal/session/session.go            Launcher interface, ErrNoUserSession
internal/session/session_windows.go    active session, user token, StartAsUser, SpawnAgent
internal/session/session_other.go      stub
internal/power/power.go (+_windows, _other)  Reboot/Shutdown/Logoff behind an interface
internal/acl/acl_windows.go (+_other)  SecureDataDir, ConfigReadable, pipe SDDL builder
internal/winsvc/run_windows.go         SCM handler (Stop, Shutdown, SessionChange) around service.Start
internal/winsvc/install_windows.go     install / uninstall / status via svc/mgr behind a Manager interface
internal/winsvc/paths.go               install dir, PATH editing helpers (portable string logic)
internal/winsvc/*_other.go             stubs
internal/update/update.go              stage + verify; Swap helper with rollback behind interfaces
internal/peerapi/system.go             /v1/sysinfo, /v1/ps, /v1/kill, /v1/start, /v1/power + client methods
internal/peerapi/desktop.go            /v1/screenshot, /v1/input + client methods
internal/peerapi/update.go             /v1/update + client method
internal/runners/runners.go            ExecRunner gains Launcher (modify)
internal/service/service.go            Options for mode-specific deps (modify)
internal/localapi/listen_windows.go    server verification on Dial, callerName cache (modify)
internal/cli/system.go                 info, ps, kill, start, power
internal/cli/desktop.go                screenshot, click, move, scroll, type, key
internal/cli/update.go                 update
internal/cli/service.go                install, uninstall, status, hidden agent + swap (modify)
docs/manual-test-checklist.md          real-hardware checks (Task 14)
```

---

### Task 1: Desktop types, key parser, coordinate mapping

**Files:** Create `internal/desktop/desktop.go`, `keys.go`, `coords.go`; Test `keys_test.go`, `coords_test.go`

**Interfaces:**
- Produces:
  - `type Rect struct{ X, Y, W, H int }` (JSON `x,y,w,h`); `type Monitor struct{ Index int; Rect Rect; Primary bool; Name string }` (JSON snake_case).
  - `type Desktop interface { Monitors(ctx) ([]Monitor, error); Screenshot(ctx, monitor int) ([]byte /*PNG*/, Rect, error); Input(ctx, ev InputEvent) error }` — `monitor = -1` means the whole virtual desktop.
  - `type InputEvent struct { Kind string /* move|click|scroll|type|key */; X, Y int; Button string /* left|right|middle */; Double bool; Delta int /* wheel notches, + = up */; Text string; Keys string }` (JSON snake_case).
  - `var ErrUnsupported, ErrNoDesktop = errors.New(…)`.
  - `func ParseKeys(s string) ([]uint16, error)` → virtual-key codes in press order (modifiers first). Accepts `ctrl, alt, shift, win`, letters, digits, `f1..f24`, `enter, esc, tab, space, backspace, delete, home, end, pgup, pgdn, up, down, left, right, insert, printscreen`, joined by `+`, case-insensitive. Unknown → error naming the token.
  - `func ToAbsolute(x, y int, virtual Rect) (ax, ay int32, err error)` → SendInput absolute coordinates for `MOUSEEVENTF_VIRTUALDESK`: `ax = ((x - virtual.X) * 65535) / (virtual.W - 1)` (same for y); error if the point lies outside `virtual`.

- [ ] **Step 1: Write failing tests:** `TestParseKeys` table (`ctrl+s` → [VK_CONTROL, 'S']; `Ctrl+Shift+Esc`; `win+r`; `f5`; `alt+f4`; `ctrl+` → error; `hyper+x` → error mentioning "hyper"); `TestToAbsolute_SingleMonitor` (0,0 → 0,0; 1919,1079 on 1920×1080 → 65535,65535); `TestToAbsolute_MultiMonitorNegativeOrigin` (virtual = {-1920,0,5760,2160}: point (-1920,0) → (0,0), (3839,2159) → (65535,65535)); `TestToAbsolute_OutsideIsError`; `TestScreenshotAndClickShareCoordinates` (a pixel's position in a whole-desktop screenshot of size virtual.W×virtual.H equals the (x,y) passed to `ToAbsolute` after adding `virtual.X/Y`).
- [ ] **Step 2: Run** `go test ./internal/desktop/` → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(desktop): key parser and virtual-desktop coordinate mapping`.

### Task 2: In-process screen capture and input (Windows)

**Files:** Create `internal/desktop/local_windows.go`, `local_other.go`; Test `local_windows_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces: `func NewLocal() Desktop`.
  - Process is made per-monitor DPI aware v2 once (`SetProcessDpiAwarenessContext(-4)`, ignore "already set").
  - Every call first switches the calling OS thread to the current input desktop (`runtime.LockOSThread`; `OpenInputDesktop(0, false, GENERIC_ALL)`; `SetThreadDesktop`; restore and close after) — this is what makes the logon screen and UAC prompts capturable when running as SYSTEM in the user session; `ErrNoDesktop` if `OpenInputDesktop` fails.
  - `Monitors`: `EnumDisplayMonitors` + `GetMonitorInfo`; index order = enumeration order; virtual rect from `GetSystemMetrics(SM_XVIRTUALSCREEN…)`.
  - `Screenshot`: GDI — `GetDC(0)`, `CreateCompatibleBitmap`, `BitBlt(SRCCOPY|CAPTUREBLT)`, `GetDIBits` 32-bit top-down → `image.RGBA` → `png.Encode` (`png.BestSpeed`). DXGI is deferred to Plan 3 (live streaming).
  - `Input`: `SendInput` — mouse with `MOUSEEVENTF_ABSOLUTE|MOUSEEVENTF_VIRTUALDESK` via `ToAbsolute`; click = move + down + up (double = twice within the double-click time); scroll = `MOUSEEVENTF_WHEEL` × `Delta*120`; type = `KEYEVENTF_UNICODE` down/up per UTF-16 unit; key = `ParseKeys` presses then releases in reverse. Returns an error if `SendInput` inserted fewer events than requested (blocked by UIPI).

- [ ] **Step 1: Write tests** (skipped unless `RC_DESKTOP_TESTS=1`): `TestLocal_MonitorsCoverVirtualDesktop`, `TestLocal_ScreenshotSizeMatchesRect` (whole desktop and monitor 0; PNG decodes; size = rect). **No input test touches the real desktop** — `Input` is covered by a unit test of the event builder: extract `func buildInputs(ev InputEvent, virtual Rect) ([]input, error)` and test it in a normal (non-opt-in) test `TestBuildInputs_ClickRightDouble`, `TestBuildInputs_TypeUnicodeSurrogates` ("°Ж😀"), `TestBuildInputs_KeyReleaseOrder`.
- [ ] **Step 2–4:** RED → implement → GREEN (run once with `RC_DESKTOP_TESTS=1` locally and paste the output in the report).
- [ ] **Step 5: Commit** `feat(desktop): GDI capture and SendInput on the input desktop`.

### Task 3: System info, processes, kill

**Files:** Create `internal/sysinfo/sysinfo.go`, `sysinfo_windows.go`, `sysinfo_other.go`; Test `sysinfo_test.go`

**Interfaces:**
- Produces:
  - `type Info struct { OS, Version, Hostname string; Uptime time.Duration /* JSON uptime_s */; CPULoad float64 /* 0..100 */; RAMTotal, RAMUsed uint64; LoggedInUser string; Monitors []desktop.Monitor; RCVersion string }` (JSON snake_case; monitors filled by the caller).
  - `type Process struct { PID int; Name, User string; CPUSeconds float64; MemBytes uint64; Started time.Time }` (JSON snake_case). CPU is cumulative seconds, not a percentage (one sample, no waiting) — Ruling P2-1.
  - `type System interface { Info(ctx) (Info, error); Processes(ctx, nameFilter string) ([]Process, error); Kill(ctx, pid int) error }`; `func New() System`.
  - Windows: `RtlGetVersion`; `GetTickCount64`; CPU load from two `GetSystemTimes` samples 250 ms apart; `GlobalMemoryStatusEx`; logged-in user via `WTSGetActiveConsoleSessionId` + `WTSQuerySessionInformation(WTSUserName, WTSDomainName)` ("" if none); processes via `CreateToolhelp32Snapshot` + per-process best effort (`OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION)`, `GetProcessTimes`, `GetProcessMemoryInfo`, token user) — inaccessible fields stay zero, never fail the list; `nameFilter` is a case-insensitive substring on the exe name. `Kill` = `OpenProcess(PROCESS_TERMINATE)` + `TerminateProcess(h, 1)`; refuses PID 0, 4 and its own PID with `ErrProtected`.

- [ ] **Step 1: Write failing tests:** `TestInfo_Sane` (uptime > 0, RAMTotal > RAMUsed > 0, CPULoad within 0..100); `TestProcesses_FindsSelf` (filter = own exe name contains our PID); `TestKill_KillsChild` (start `ping -n 30 127.0.0.1` via os/exec, Kill its PID, Wait returns); `TestKill_RefusesSelfAndSystem`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(sysinfo): info, process list, kill`.

### Task 4: Peer routes and client methods for system and desktop

**Files:** Create `internal/peerapi/system.go`, `internal/peerapi/desktop.go`; Modify `internal/peerapi/server.go` (fields), `audit.go` (redaction); Test `system_test.go`, `desktop_test.go`

**Interfaces:**
- Consumes: Tasks 1, 3; `Server.Member`, `WriteJSON`, `WriteError`, `peertest`.
- Produces:
  - `Server` gains `System sysinfo.System; Desktop desktop.Desktop` (nil → 503 `unavailable` "not available on this machine").
  - Routes (member only): `GET /v1/sysinfo` (Info; monitors from `Desktop.Monitors` when available, else empty), `GET /v1/ps?name=`, `POST /v1/kill {"pid"}` (404 `not_found` for a vanished PID, 403 `forbidden` for `ErrProtected`), `GET /v1/screenshot?monitor=N` (`image/png`, headers `X-RC-Rect: x,y,w,h`), `POST /v1/input` (InputEvent → 204; `ErrNoDesktop` → 409 code `no_desktop`).
  - Audit: `/v1/input` logs `kind`, `x`, `y`, `button`, `keys`, and `text_len` — never `text` (add `text` to the redaction list *and* replace it by its length); `/v1/screenshot` logs the monitor.
  - Client: `SysInfo(ctx) (sysinfo.Info, error)`, `Processes(ctx, name string) ([]sysinfo.Process, error)`, `Kill(ctx, pid int) error`, `Screenshot(ctx, monitor int) ([]byte, desktop.Rect, error)`, `Input(ctx, ev desktop.InputEvent) error`.

- [ ] **Step 1: Write failing tests** with fakes for System and Desktop on a peertest group: `TestSysInfo_OverPeer`, `TestPs_FilterPassed`, `TestKill_ErrorMapping` (vanished → not_found, protected → forbidden), `TestScreenshot_ReturnsPNGAndRect`, `TestInput_NoDesktop409`, `TestInput_TypedTextNotInAudit` (audit event has `text_len` 11, no "hello world" anywhere in the log file), `TestNilSystem503`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(peerapi): system and desktop routes`.

### Task 5: CLI — info, ps, kill, screenshot, input

**Files:** Create `internal/cli/system.go`, `internal/cli/desktop.go`; Test `internal/cli/system_e2e_test.go`

**Interfaces:**
- Consumes: Task 4; Plan 1 CLI helpers (`withNode`, `n.client(machine)`, `mapErr`, `fail`, `usageFail`, render helpers).
- Produces commands (machine argument required, validated with `rpath.ValidName` or resolved alias):
  - `rc info <m>` (table of fields; `--json` = Info).
  - `rc ps <m> [--name x]` (table pid, name, user, cpu_s, mem, started; `--json` array, never null).
  - `rc kill <m> <pid> --yes` | `rc kill <m> --name x --yes` (name: kills every match, prints each; zero matches → exit 1 "no process named x"). Without `--yes` → exit 2.
  - `rc screenshot <m> [--monitor N] [-o file.png]` (default file `<m>-<yyyymmdd-hhmmss>.png` in the current folder; prints path and rect; `--json` `{"path","rect"}`).
  - `rc click <m> X Y [--right|--middle] [--double]`, `rc move <m> X Y`, `rc scroll <m> X Y <notches>` (negative = down), `rc type <m> "text"`, `rc key <m> ctrl+s`. Key strings validated locally with `desktop.ParseKeys` before sending (exit 2 on unknown key).
  - Node wiring for tests: `testenv.StartNode` gains an option to inject fake `System`/`Desktop` (`testenv.WithSystem`, `testenv.WithDesktop`).

- [ ] **Step 1: Write failing tests** (testenv nodes with fakes): `TestCLI_InfoJSON`, `TestCLI_PsNameFilter`, `TestCLI_KillNeedsYes` (exit 2, fake Kill never called), `TestCLI_KillByName`, `TestCLI_ScreenshotWritesFile` (file decodes, `--json` path), `TestCLI_ClickPassesCoordinates`, `TestCLI_KeyUnknownIsUsage` (exit 2, nothing sent), `TestCLI_TypeJSONHasNoText` (stdout JSON doesn't echo the text).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(cli): info, ps, kill, screenshot and input commands`.

### Task 6: Sessions — active session, user token, start as user, spawn agent

**Files:** Create `internal/session/session.go`, `session_windows.go`, `session_other.go`; Test `session_test.go`

**Interfaces:**
- Produces:
  - `var ErrNoUserSession = errors.New("nobody is logged in")`.
  - `type Launcher interface { PrepareUserCmd(cmd *exec.Cmd) (cleanup func(), err error); StartAsUser(argv []string, cwd string) (pid int, err error) }` — portable signature (no Windows types in `session.go`). Windows implementation `NewWTS()`: `PrepareUserCmd` gets the user token (`WTSGetActiveConsoleSessionId`, 0xFFFFFFFF → `ErrNoUserSession`; `WTSQueryUserToken`, ERROR_NO_TOKEN → `ErrNoUserSession`), sets `cmd.SysProcAttr.Token` and `cmd.Env` from the token's environment block (`Token.Environ(false)`), and returns a cleanup that closes the token after `Wait`; `StartAsUser` = `CreateProcessAsUser` with the user token, `lpDesktop = "winsta0\\default"`, environment from `CreateEnvironmentBlock`, `CREATE_UNICODE_ENVIRONMENT|CREATE_NEW_CONSOLE`, then closes the handles and returns the PID. Requires running as SYSTEM; otherwise returns `ErrNotService`.
  - `func SpawnAgent(exe string, args []string) (pid int, sessionID uint32, err error)` — duplicates the service's own SYSTEM token (`OpenProcessToken` + `DuplicateTokenEx(TokenPrimary)`), sets `TokenSessionId` to the active console session (works even when nobody is logged in: the session shows the logon screen), `CreateProcessAsUser` with `lpDesktop = "winsta0\\default"`, `CREATE_NO_WINDOW`.
  - `func ActiveSession() (uint32, bool)`.
  - Other OS: everything returns `ErrUnsupported`.

- [ ] **Step 1: Write tests:** pure ones run always — `TestUserToken_NoSession` (inject the WTS functions via package vars: active session 0xFFFFFFFF → `ErrNoUserSession`; ERROR_NO_TOKEN → `ErrNoUserSession`); `TestStartAsUser_NotServiceError` (not SYSTEM → `ErrNotService`). Real SYSTEM behaviour is in the manual checklist (Task 14) — tests never call `CreateProcessAsUser`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(session): user token, start as user, agent spawn`.

### Task 7: `exec --as user` and `rc start`

**Files:** Modify `internal/runners/runners.go` (+ new `asuser_windows.go`, `asuser_other.go`), `internal/peerapi/system.go` (start route), `internal/cli/system.go` (start command), `internal/cli/exec.go` (error hint); Test `internal/runners/asuser_test.go`, `internal/cli/start_e2e_test.go`

**Interfaces:**
- Consumes: Task 6 `Launcher`, Task 4 routes, Plan 1 `ExecRunner`.
- Produces:
  - `type ExecRunner struct { Launcher session.Launcher }` (nil = foreground mode: both `As` values run as the node's account, as in Plan 1). When `Launcher != nil` and `As == "user"` (or empty): call `Launcher.PrepareUserCmd(cmd)` before `Start` and run its cleanup after `Wait`; the Job Object tree-kill works unchanged. `ErrNoUserSession` → the runner returns exit -1 with error text `no_user_session: nobody is logged in on <machine> — use --as system`.
  - Console programs run this way have no visible window (their output is captured); GUI programs belong to `rc start` — documented in README.
  - `POST /v1/start {"argv","cwd"}` → `{"pid"}`; uses `Launcher.StartAsUser`; nil Launcher (foreground) → starts with `os/exec` detached (`CREATE_NEW_PROCESS_GROUP|DETACHED_PROCESS`) as the node's account; `ErrNoUserSession` → 409 `no_user_session`. Client `Start(ctx, argv []string, cwd string) (int, error)`.
  - CLI `rc start <m> [--cwd d] -- program args…` prints the PID (`--json` `{"pid"}`); `rc exec` maps the job error text prefix `no_user_session:` to a clear message plus the `--as system` hint (exit 1).

- [ ] **Step 1: Write failing tests:** `TestExecAsUser_UsesLauncher` (fake Launcher whose PrepareUserCmd only sets an env var `RC_TEST_AS_USER=1` → the command (`cmd /c echo %RC_TEST_AS_USER%`) prints 1, cleanup called after exit); `TestExecAsUser_NoSessionError` (fake returns `ErrNoUserSession` → job failed, error text prefix); `TestExecAsSystem_IgnoresLauncher`; `TestStart_ForegroundStartsDetached` (`cmd /c exit 0` starts, PID > 0); `TestCLI_ExecNoUserSessionHint` (exit 1, message contains "--as system").
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: exec --as user and rc start`.

### Task 8: Windows service mode

**Files:** Create `internal/winsvc/run_windows.go`, `run_other.go`; Modify `internal/service/service.go` (Options), `internal/cli/service.go` (`run` detects SCM); Test `internal/winsvc/run_test.go`, `internal/service/options_test.go`

**Interfaces:**
- Consumes: `service.Start`, Tasks 2, 3, 6, 7.
- Produces:
  - `service.Start(ctx, cfg, opts ...Option)` with `type Option func(*deps)`: `WithSystem(sysinfo.System)`, `WithDesktop(desktop.Desktop)`, `WithLauncher(session.Launcher)`. Defaults when no option is given: `sysinfo.New()`, `desktop.NewLocal()`, nil Launcher (foreground behaviour). These populate `peerapi.Server.System/Desktop`, `ExecRunner.Launcher` and the start route.
  - `func winsvc.IsService() bool` (`svc.IsWindowsService()`).
  - `func winsvc.Run(name string, start func(ctx context.Context) (stop func() error, err error), onSession func(event uint32, sessionID uint32)) error` — `svc.Run` with a handler accepting `Stop|Shutdown|SessionChange`; reports `StartPending → Running → StopPending → Stopped`; Stop/Shutdown cancel the ctx and call `stop` with a 20 s deadline; SessionChange events are forwarded to `onSession`.
  - `rc service run`: if `winsvc.IsService()`, run under the SCM with options `WithLauncher(session.NewWTS())` and `WithDesktop(agentClient)` (Task 9), firewall ensured as before; else the Plan 1 console behaviour. Logs in service mode go to `<DataDir>\service.log` (rotated 1 MB × 3, plain text).

- [ ] **Step 1: Write failing tests:** `TestHandler_StopCancelsAndStops` and `TestHandler_SessionChangeForwarded` (drive the handler's `Execute` with fake `ChangeRequest` channels — no SCM involved); `TestStartOptions_DefaultsAndOverrides` (fake System/Desktop reach `peerapi.Server`; Launcher reaches `ExecRunner`).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(winsvc): run under the service control manager`.

### Task 9: Session agent and supervisor

**Files:** Create `internal/desktop/agent.go`, `internal/winsvc/supervisor.go`; Modify `internal/cli/service.go` (hidden `rc agent`); Test `internal/desktop/agent_test.go`, `internal/winsvc/supervisor_test.go`

**Interfaces:**
- Consumes: Tasks 1, 2, 6, 8.
- Produces:
  - `func ServeAgent(ctx, ln net.Listener, d Desktop) error` — HTTP/1.1 over the listener: `GET /monitors`, `GET /screenshot?monitor=N` (PNG + `X-RC-Rect`), `POST /input` (InputEvent), errors as `{"error":{"code","message"}}` with `no_desktop` mapped.
  - `type AgentClient struct{ … }` implementing `Desktop` via `func NewAgentClient(dial func(ctx) (net.Conn, error)) *AgentClient`; per-call timeout 10 s; a dial failure returns `ErrNoDesktop` ("the desktop helper isn't running yet").
  - Hidden command `rc agent --pipe <name>`: listens on `<name>` with SDDL `D:P(A;;GA;;;SY)` (SYSTEM only), serves `desktop.NewLocal()`, exits when the pipe has had no client for 10 min or when its parent service process exits (watch the parent PID handle).
  - `type Supervisor struct` in winsvc: `NewSupervisor(spawn func(exe string, args []string) (pid int, session uint32, err error), exe string) *Supervisor`; `Start(ctx)` spawns the agent for the active session with pipe name `\\.\pipe\rigcontrol-agent-<session>`; `OnSession(event, id)` on `WTS_CONSOLE_CONNECT`, `WTS_SESSION_LOGON`, `WTS_SESSION_LOGOFF` kills the old agent (by PID) and spawns a new one for the current console session; respawns with backoff (1 s → 30 s) if the agent process exits; `Dial(ctx)` dials the current session's pipe — this is what `AgentClient` uses.

- [ ] **Step 1: Write failing tests:** `TestAgent_RoundTripOverPipe` (ServeAgent on a test pipe with a fake Desktop; AgentClient Screenshot/Input/Monitors match; `no_desktop` mapped back to `ErrNoDesktop`); `TestSupervisor_RespawnsOnSessionChange` (fake spawn records calls: initial spawn, `WTS_SESSION_LOGON` → old PID killed via injected kill func, new spawn with the new session); `TestSupervisor_NoUserSessionStillSpawnsAgent` (session with nobody logged in still gets an agent); `TestSupervisor_BackoffOnCrash`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: session agent for screen and input`.

### Task 10: Data-folder ACL and pipe hardening

**Files:** Create `internal/acl/acl_windows.go`, `acl_other.go`; Modify `internal/localapi/listen_windows.go`, `internal/cli/service.go` (`loadConfig`), `internal/cli/node.go` (`nodeDownMsg`); Test `internal/acl/acl_test.go`, `internal/localapi/verify_test.go`, `internal/cli/config_test.go`

**Interfaces:**
- Produces:
  - `const DataDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"` (protected, inherited by children) and `const ConfigSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"` (config.json readable by Users — it holds no secrets).
  - `func acl.SecureDataDir(dir string) error` — sets `DataDirSDDL` on the folder (propagating to existing children with `SetNamedSecurityInfo`/`TreeSetNamedSecurityInfo`), then `ConfigSDDL` on `config.json` if present. Called by install (Task 11) and at every service-mode start (idempotent).
  - `loadConfig`: if reading `config.json` fails with access denied, use `config.Default()` with `DataDir` set and print one warning (`warn` code `config_unreadable`) — never fail.
  - Pipe server verification in `localapi.Dial`: after connecting, `GetNamedPipeServerProcessId` on the client handle → the server process's token user SID must be `S-1-5-18` (SYSTEM) or equal to the CLI's own user SID; otherwise close and return `ErrUntrustedServer` (the CLI says "something else is using RigControl's pipe name — refusing to talk to it"). Inject the SID lookup for tests.
  - `callerName` results cached per SID (`sync.Map`), so `LookupAccount` runs once per account, not per connection (Plan 1 follow-up T15 #4).
  - `nodeDownMsg` becomes: "RigControl isn't running on this PC — check `rc service status`; if it isn't installed, run `rc service install` in an admin console (or `rc service run` to try it without installing)".

- [ ] **Step 1: Write failing tests:** `TestDataDirSDDL` and `TestConfigSDDL` parse with `windows.SecurityDescriptorFromString` and contain exactly the expected ACEs (protected flag set; no Everyone/Users ACE on the folder); `TestSecureDataDir_TempDir` (run on a temp folder: afterwards the folder's DACL equals DataDirSDDL's ACEs and `config.json` grants BU read — this only changes a temp folder the test owns); `TestLoadConfig_AccessDeniedFallsBackToDefaults` (inject a read func returning access denied); `TestDial_RejectsUntrustedServer` and `TestDial_AcceptsSameUser` (injected SID lookup); `TestCallerNameCached`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: lock down the data folder and verify the pipe server`.

### Task 11: `rc service install | uninstall | status`

**Files:** Create `internal/winsvc/install_windows.go`, `install_other.go`, `paths.go`; Modify `internal/cli/service.go`; Test `internal/winsvc/install_test.go`, `paths_test.go`

**Interfaces:**
- Consumes: Tasks 8, 10; `internal/firewall`; `config.Load/Save`.
- Produces:
  - `type Manager interface { Exists(name string) bool; Stop(name string, timeout time.Duration) error; Create(name, exePath string, args []string) error /* LocalSystem, auto start, recovery restart 5 s ×3, description */; UpdateBinary(name, exePath string, args []string) error; Start(name string) error; Delete(name string) error; State(name string) (string, error) }` — real implementation on `svc/mgr`; a fake in tests.
  - `type Env interface { IsElevated() bool; CopyFile(src, dst string) error; AddToSystemPath(dir string) error; RemoveFromSystemPath(dir string) error; CurrentUserSID() string; SecureDataDir(dir string) error; EnsureFirewall(port, discoveryPort int) }` — real implementation (registry `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment\Path` as `REG_EXPAND_SZ`, then broadcast `WM_SETTINGCHANGE`); a fake in tests.
  - `func Install(m Manager, e Env, cfg config.Config, self string) (Result, error)`:
    1. Not elevated → `ErrNeedAdmin` ("run this in an admin console").
    2. If the service exists: `Stop` (30 s).
    3. Copy `self` (os.Executable) to `C:\Program Files\RigControl\rc.exe` unless it's the same file.
    4. Add `CurrentUserSID()` to `cfg.AllowedSIDs` if missing; `cfg.Save()`.
    5. `SecureDataDir`, `EnsureFirewall`, `AddToSystemPath(installDir)` (no duplicate entry; case-insensitive compare).
    6. `Create` or `UpdateBinary` with args `service run`; `Start`; wait up to 30 s for the pipe to answer `/local/self`.
    Result lists every step done (for the CLI to print). Data folder and group membership are never touched.
  - `func Uninstall(m, e, purge bool) error` — stop, delete service, remove from PATH, remove firewall rules (`netsh … delete rule name=…`, only our two names), keep the data folder unless `--purge --yes` (then delete it). Not elevated → `ErrNeedAdmin`.
  - `func Status(m) Status` → `{installed, state, version, pipe_ok, firewall_ok, path_ok}`.
  - CLI: `rc service install`, `rc service uninstall [--purge --yes]`, `rc service status` (works non-elevated; `--json`). `install` prints a short "what's next" (`rc group create` on the main PC / `rc group pair` + `join` on others).
  - `paths.go`: `func AddPathEntry(path, dir string) string` / `RemovePathEntry` — pure string logic, portable, tested.

- [ ] **Step 1: Write failing tests** (fakes only — no real service, registry or PATH): `TestInstall_NeedsAdmin`, `TestInstall_FreshInstallSteps` (order: copy, config, ACL, firewall, PATH, create, start), `TestInstall_Idempotent` (service exists → stop, UpdateBinary, start; AllowedSIDs not duplicated; PATH not duplicated), `TestInstall_RecordsInstallingUserSID`, `TestInstall_KeepsDataDirAndGroup` (trust files untouched), `TestUninstall_KeepsDataUnlessPurge`, `TestAddPathEntry_NoDuplicatesCaseInsensitive`, `TestRemovePathEntry`. Optional `RC_ADMIN_TESTS=1` test installs a service named `RigControlTest` from a temp copy and removes it — never `RigControl`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: rc service install, uninstall and status`.

### Task 12: Power — reboot, shutdown, log off

**Files:** Create `internal/power/power.go`, `power_windows.go`, `power_other.go`; Modify `internal/peerapi/system.go`, `internal/cli/system.go`; Test `internal/power/power_test.go`, `internal/cli/power_e2e_test.go`

**Interfaces:**
- Produces:
  - `type Power interface { Reboot(delay time.Duration, reason string) error; Shutdown(delay time.Duration, reason string) error; Logoff() error }`; Windows: enable `SeShutdownPrivilege`, `InitiateSystemShutdownEx(nil, reason, delaySeconds, force=false, reboot, SHTDN_REASON_FLAG_PLANNED)`; `Logoff` = `WTSLogoffSession(WTS_CURRENT_SERVER_HANDLE, activeSession, false)` (`ErrNoUserSession` if none).
  - `Server.Power power.Power` (nil → 503); `POST /v1/power {"action":"reboot|shutdown|logoff"}` → 202, executed with a 10 s delay so the response and audit write complete first; unknown action → 400.
  - CLI `rc power <m> reboot|shutdown|logoff --yes` (exit 2 without `--yes`); prints "astrorig will reboot in 10 seconds".
  - `service.WithPower` option; default real implementation; tests inject a fake.

- [ ] **Step 1: Write failing tests:** `TestPowerRoute_CallsFakeWithDelay`, `TestPowerRoute_UnknownAction400`, `TestCLI_PowerNeedsYes` (fake never called), `TestCLI_PowerRebootJSON`. No test uses the real implementation.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: remote reboot, shutdown and log off`.

### Task 13: Remote update with rollback

**Files:** Create `internal/update/update.go`, `swap.go`, `internal/peerapi/update.go`, `internal/cli/update.go`; Modify `internal/cli/service.go` (hidden `service swap`); Test `internal/update/update_test.go`, `swap_test.go`, `internal/peerapi/update_test.go`, `internal/cli/update_e2e_test.go`

**Interfaces:**
- Produces:
  - `POST /v1/update` (member only) with headers `X-RC-SHA256` and `Content-Length` (≤ 100 MB, else 413); body streamed to `<installDir>\rc.new.exe`, SHA-256 verified (mismatch → delete, 400); refused with 409 `not_service` when the node isn't running as the installed service. On success responds 202, then launches the helper detached: `rc.new.exe service swap --service RigControl --dir <installDir> --expect-version <v>` (new console-less process, `DETACHED_PROCESS|CREATE_NEW_PROCESS_GROUP`, not in any job).
  - `type Controller interface { Stop(timeout) error; Start() error; Healthy(ctx) (version string, ok bool) }` and `func Swap(c Controller, fs FS, dir, expectVersion string, wait time.Duration /* 60 s */) error`:
    1. `Stop`.
    2. Rename `rc.exe` → `rc.old.exe` (replace an older one), `rc.new.exe` → `rc.exe`.
    3. `Start`; poll `Healthy` until it reports `expectVersion` or `wait` elapses.
    4. On failure: `Stop`, restore `rc.old.exe` → `rc.exe`, `Start`; return the error (written to `service.log` by the caller).
  - Version: `peerapi.Version` set at build time; the CLI sends its own version in header `X-RC-Version`, passed to the helper as `--expect-version`. If the uploaded SHA-256 equals the hash of the node's own running exe, the node answers 200 `{"up_to_date":true}` and does nothing.
  - Install dir for staging = the directory of the node's own `os.Executable()`.
  - CLI `rc update <m>` | `rc update --all` (all online members, this PC last, all through the same `/m/<machine>/v1/update` route); per machine prints `updated | up to date | failed: …`; exit 4 if some failed, 3 if none reachable.

- [ ] **Step 1: Write failing tests:** `TestSwap_Success` (fake controller healthy with new version), `TestSwap_RollsBackWhenNewVersionFailsHealthCheck` (fake never healthy → old exe restored, Start called twice, error returned — using a temp dir FS), `TestSwap_RollsBackWhenStartFails`, `TestUpdateRoute_ShaMismatch400`, `TestUpdateRoute_TooLarge413`, `TestUpdateRoute_NotService409`, `TestUpdateRoute_UpToDate`, `TestCLI_UpdateAllReportsPerMachine` (fake route behaviour via testenv option `WithUpdater`).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: remote update with automatic rollback`.

### Task 14: README, manual checklist, Plan 1 leftovers that touch this plan

**Files:** Modify `README.md`; Create `docs/manual-test-checklist.md`; Modify `docs/superpowers/plans/2026-12-04-plan1-followups.md` (mark items this plan closed)

- [ ] **Step 1: README:** replace "First-time setup (this stage)" with: download/build `rc.exe` → admin console → `rc service install` → (main PC) `rc group create` / (others) `rc group pair` + `rc group join` → `rc machines`. Remove the manual firewall section (keep one fallback line). New sections: Screen and input (`screenshot`, `click`, coordinates note, `type`, `key`, "the logon screen is visible too"), Programs (`exec --as user|system`, `start` for GUI programs, `ps`, `kill --yes`), Power (`power … --yes`), Updating (`rc update --all`, rollback), Service (`status`, `uninstall`, `--purge`). Update "Known limitations" (remove the items this plan delivers; keep: DXGI/live viewer in Plan 3; Ctrl+Alt+Del in Plan 3; `-race` not run).
- [ ] **Step 2: Manual checklist** (`docs/manual-test-checklist.md`), each item with expected result: install on a fresh PC; reboot → reachable before logon; `rc screenshot` shows the logon screen; log in remotely by `type` + `key enter`; UAC prompt visible and clickable; `exec` as user sees the user's profile (`echo %USERPROFILE%`); `start` NINA appears on the rig's screen; RDP session switch → agent follows; high-DPI two-monitor click accuracy; `power reboot`; `update` to a newer build; `update` to a deliberately broken build (rolls back); non-elevated console can use `rc`; a second local account cannot read `C:\ProgramData\RigControl\ca.key`.
- [ ] **Step 3:** Mark in the follow-ups doc: data-dir ACL, pipe squatting, callerName cache — closed by Plan 2.
- [ ] **Step 4: Run** `go vet ./...`, `go test ./... -count=1`, `GOOS=linux go build ./...` → PASS.
- [ ] **Step 5: Commit** `docs: Plan 2 README, manual test checklist`.
