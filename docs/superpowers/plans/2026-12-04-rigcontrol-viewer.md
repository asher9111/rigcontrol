# RigControl — Plan 3: Viewer Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Radmin-like viewer (`rc-viewer.exe`): main window with the household's PCs, a live full-control / view-only session window, and a two-pane file manager — light on the rig's fanless N100.

**Architecture:** The rig's session agent captures one monitor (DXGI, GDI fallback on the logon/UAC desktop), sends only changed regions as JPEG/PNG tiles in a length-prefixed binary stream, and takes a second long-lived stream of input events. The service, the peer API and the local `/m/<machine>` proxy pass those byte streams through untouched. `rc-viewer.exe` is a WebView2 window whose page is served by an in-process HTTP server on 127.0.0.1 (random port + token); that back end talks only to the local node's pipe.

**Tech Stack:** Go 1.27, `golang.org/x/sys/windows`, `github.com/jchv/go-webview2` (pure Go), optionally `github.com/kirides/go-d3d` for DXGI duplication (pure Go; hand-rolled COM if it doesn't fit), stdlib `image/jpeg`, `image/png`; plain HTML/CSS/JS embedded with `embed`.

**Spec:** `docs/specs/2026-12-04-rigcontrol-design.md` §7 and §7.1 (the design this plan implements). Plans 1–2 are merged on main.

## Global Constraints

- **Tests must never:** open a window or WebView2, capture the real screen (except opt-in `RC_DESKTOP_TESTS=1`), inject real input, read or write the real clipboard (inject it), write the registry, install anything, or bind a non-loopback address. Windows-only code in `*_windows.go`; `GOOS=linux go build ./...` and `go vet` stay green (other-OS stubs return `ErrUnsupported`).
- **Frame stream** (`application/x-rc-frames`): messages `[type byte][uint32 big-endian length][payload]`. Types: `'H'` JSON `{"rect":{"x","y","w","h"},"monitor":N}` (first message); `'F'` = `uint32 seq, uint16 n`, then n × (`uint16 x, y, w, h` relative to the monitor; `uint8 format` 1=JPEG 2=PNG; `uint32 len`; bytes); `'K'` keepalive (empty); `'E'` JSON `{"code","message"}` then end.
- **Capture & encode:** tile diff 64×64; encoded regions ≤ 256×256; quality presets `fast` = JPEG 60, `balanced` = JPEG 80 (default), `sharp` = PNG `BestSpeed`; fps ∈ {5, 10 (default), 20}; keepalive after 2 s without a frame; **latest-wins** — at most one frame in flight, changes arriving meanwhile are merged; nothing is sent while the screen is still.
- **Live input:** JSON lines of `desktop.InputEvent`; when the input stream ends for any reason the rig releases every key and button still held. View only opens no input stream.
- **Audit:** live sessions log start and stop (monitor, fps, quality, duration_s, bytes / events) — never keystrokes, never clipboard text (`text_len` only).
- **Viewer back end:** listens on `127.0.0.1:0` only; a random 32-byte hex token is passed once in the start URL and set as cookie `rcv` (HttpOnly, SameSite=Strict); every other request without the matching cookie, or with a Host other than `127.0.0.1:<port>`, gets 403. It talks to RigControl only via `localapi.Dial` (pipe, owner-verified).
- **Themes:** Light/Dark CSS tokens on `:root[data-theme=…]`; default follows `HKCU\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize\AppsUseLightTheme` (0 = dark); choice persisted in `%APPDATA%\RigControl\viewer.json`.
- **Rig budget:** main-window thumbnail = selected PC only, every 5 s, max 320 px wide JPEG, paused while the window is hidden; session streams stop while minimised.
- Everything setup needs (viewer copy, Start-menu shortcut, Ctrl+Alt+Del policy) is done by `rc service install` and undone by `uninstall` (owner requirement).

## Decisions made in this plan (for the owner to check)

- P3-1: separate `rc-viewer.exe`; each window is its own process.
- P3-2: WebView2 via go-webview2 (no Wails, no npm).
- P3-3: live view shows one monitor at a time (selector); no whole-desktop live view.
- P3-4: JPEG/PNG tiles, not H.264.
- P3-5: keyboard sends scan codes, so the rig's own keyboard layout applies.
- P3-6: clipboard is text only; synced when the session window gains/loses focus, plus buttons.
- P3-7: install sets `SoftwareSASGeneration` so Ctrl+Alt+Del works; uninstall restores it.
- P3-8: terminal is Plan 4; the viewer isn't carried by `rc update` (re-run install to update it).
- P3-9: the 5-second thumbnail requests are not written to the audit log one by one (they would flood it); live sessions are.

## Review Focus

1. **Slow Wi-Fi to the rig** → the picture lags but never builds a backlog; input still flows. Test: Task 2 `TestStream_SlowWriterSendsLatestOnly`.
2. **Viewer closed or crashed mid-drag / with Shift held** → the rig releases everything. Tests: Task 4 `TestInputSession_ReleaseAllReverseOrder`, Task 5 `TestAgentInputStream_ReleasesOnDisconnect`, Task 10 `TestSession_CloseEndsRemoteInput`.
3. **Rig switches to the logon screen or a UAC prompt during a session** → the stream keeps going (GDI), then returns to DXGI. Test: Task 3 `TestSwitching_FallsBackAndRecovers`.
4. **High-DPI viewer window, 4K rig monitor left of the primary** → a click lands on the pixel under the viewer's cursor. Test: Task 10 `TestMapNormalized_MultiMonitor`.
5. **Another local process hits the viewer's loopback port** → 403 without the token. Tests: Task 8 `TestServer_RejectsWithoutToken`, `TestServer_RejectsForeignHost`.

---

## File Structure

```
internal/winutil/inputdesktop_windows.go   OnInputDesktop(func) + lazy DPI awareness (moved from desktop)
internal/screen/frames.go                  Writer / Reader for the frame stream
internal/screen/tiles.go                   DiffTiles, Merge, Split
internal/screen/encode.go                  Quality, EncodeTile
internal/screen/stream.go                  Options, Capturer, Stream loop
internal/screen/gdi_windows.go             CaptureGDI + GDI capturer
internal/screen/dxgi_windows.go            DXGI capturer; switching.go: fallback wrapper
internal/screen/*_other.go                 stubs
internal/desktop/inputsession.go           InputSession (held keys/buttons, ReleaseAll)
internal/desktop/live.go                   Live interface; Local implements it
internal/desktop/agent.go                  + /stream, /input/stream, /clipboard; AgentClient implements Live
internal/clipboard/clipboard*.go           Get/Set text (message-only window)
internal/sas/sas*.go                       SendSAS
internal/peerapi/live.go                   /v1/screen/stream, /v1/input/stream, /v1/clipboard, /v1/sas + client
internal/viewer/server.go, settings.go, theme_windows.go, node.go, launch.go
internal/viewer/api_main.go, api_session.go, api_files.go
internal/viewer/ui/                        theme.css, main.html/js, session.html/js, files.html/js, frames.js, keys.js
cmd/rcviewer/main_windows.go, main_other.go
internal/xfer/copy.go                      Copy() shared by `rc cp` and the file manager
build.ps1                                  builds rc.exe and rc-viewer.exe with the version
```

---

### Task 1: Frame stream, tile diff, encoding

**Files:** Create `internal/screen/frames.go`, `tiles.go`, `encode.go`; Test `frames_test.go`, `tiles_test.go`, `encode_test.go`

**Interfaces — Produces:**
- `type Tile struct{ X, Y, W, H int; Format byte; Data []byte }`; `type Frame struct{ Seq uint32; Tiles []Tile }`; consts `FormatJPEG = 1`, `FormatPNG = 2`.
- `type Header struct{ Rect image.Rectangle; Monitor int }` (JSON as in Global Constraints); `type ErrMsg struct{ Code, Message string }`.
- `NewWriter(io.Writer) *Writer` with `Header(Header) error`, `Frame(Frame) error`, `Keepalive() error`, `Error(code, msg string) error` — each flushes if the writer implements `http.Flusher`-like `Flush()`.
- `NewReader(io.Reader) *Reader` with `Next() (Msg, error)`; `type Msg struct{ Type byte; Header *Header; Frame *Frame; Err *ErrMsg }`; payloads > 64 MiB → error.
- `DiffTiles(prev, cur *image.RGBA, size int) []image.Rectangle` (prev nil → whole image); `Merge(a, b []image.Rectangle) []image.Rectangle` (union of tile sets, no duplicates); `Split(rs []image.Rectangle, max int) []image.Rectangle`.
- `type Quality string` (`QualityFast`, `QualityBalanced`, `QualitySharp`), `ParseQuality(string) (Quality, error)`; `EncodeTile(img *image.RGBA, r image.Rectangle, q Quality) (Tile, error)`.

- [ ] **Step 1: Failing tests:** `TestFrames_RoundTrip` (H, F with 3 tiles, K, E read back equal); `TestFrames_RejectsOversize`; `TestDiffTiles_SinglePixelChange` (1920×1080, one pixel at (100,70) changed → exactly tile (64,64)-(128,128)); `TestDiffTiles_EdgeTiles` (1000×500: partial right/bottom tiles clipped to bounds); `TestSplit_Max256`; `TestMerge_Dedupes`; `TestEncodeTile_JPEGAndPNGDecode` (decoded size = rect size; sharp is lossless).
- [ ] **Step 2–4:** RED → implement → GREEN (`go test ./internal/screen/`).
- [ ] **Step 5: Commit** `feat(screen): frame stream, tile diff and encoding`.

### Task 2: GDI capturer and the stream loop

**Files:** Create `internal/winutil/inputdesktop_windows.go` (+`_other.go`), `internal/screen/stream.go`, `gdi_windows.go`, `screen_other.go`; Modify `internal/desktop/local_windows.go` (use winutil + `screen.CaptureGDI`); Test `stream_test.go`, `gdi_windows_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `winutil.OnInputDesktop(f func() error) error` and `winutil.EnsureDPIAware()` — moved verbatim (behaviour unchanged) from `internal/desktop/local_windows.go`; desktop keeps working through them.
  - `screen.CaptureGDI(r image.Rectangle) (*image.RGBA, error)` (virtual-desktop coordinates; desktop's Screenshot now uses it).
  - `type Capturer interface { Rect() image.Rectangle; Next(timeout time.Duration) (img *image.RGBA, dirty []image.Rectangle, err error); Close() error }` — `img == nil` means no change before timeout; dirty is monitor-relative.
  - `NewGDICapturer(monitor int, rect image.Rectangle) Capturer` — each Next captures on the input desktop and returns `DiffTiles(prev, cur, 64)`; empty diff → nil image.
  - `type Options struct{ Monitor, FPS int; Quality Quality }`; `(Options) Validate() error` (fps ∈ {5,10,20}, monitor ≥ 0).
  - `Stream(ctx context.Context, c Capturer, o Options, w *Writer) error`: writes Header first; ticks every 1/fps; merges dirty regions while a send is in flight (one sender goroutine, channel capacity 1); encodes from the newest image only; Keepalive after 2 s without a frame; returns nil on ctx cancel, writes `'E'` on capture errors it can't recover from.

- [ ] **Step 1: Failing tests** (fake capturer, fake clock or short fps): `TestStream_HeaderFirst`; `TestStream_NothingWhileStill` (capturer reports no change for 2.5 s → only H and one K); `TestStream_SlowWriterSendsLatestOnly` (writer blocks 300 ms per frame, capturer changes every tick → frames sent ≤ 1 + elapsed/300ms, last frame's pixels equal the last captured image); `TestStream_CancelReturnsNil`; `TestOptions_Validate`. Opt-in `TestGDICapturer_Real` (`RC_DESKTOP_TESTS=1`): two Next calls, second with no change returns nil image.
- [ ] **Step 2–4:** RED → implement → GREEN; also `go test ./internal/desktop/` stays green (move is behaviour-neutral).
- [ ] **Step 5: Commit** `feat(screen): GDI capturer and latest-wins stream loop`.

### Task 3: DXGI capturer with GDI fallback

**Files:** Create `internal/screen/dxgi_windows.go`, `switching.go`; Test `switching_test.go`, `dxgi_windows_test.go`

**Interfaces:**
- Produces: `NewDXGICapturer(monitor int) (Capturer, error)` (Desktop Duplication for that output; dirty + move rects → dirty; returns `ErrAccessLost` on `DXGI_ERROR_ACCESS_LOST` / desktop switch); `var ErrAccessLost`; `OpenCapturer(monitor int) (Capturer, error)` returns `newSwitching(dxgiFactory, gdiFactory)`.
- `switching` capturer: starts on DXGI; on `ErrAccessLost` or DXGI create failure switches to GDI and retries DXGI every 2 s; the first Next after any switch returns the full image as dirty (the viewer may be stale).
- Prefer `github.com/kirides/go-d3d/outputduplication` if it builds without cgo on Go 1.27 and its license is MIT/BSD/Apache; otherwise hand-roll the COM calls (D3D11CreateDevice, IDXGIOutput1.DuplicateOutput, AcquireNextFrame, GetFrameDirtyRects/MoveRects, CopyResource to a CPU-readable staging texture, Map). Always ReleaseFrame. Record the choice in the report.

- [ ] **Step 1: Failing tests** (fake factories): `TestSwitching_FallsBackAndRecovers` (DXGI returns ErrAccessLost → GDI frames with full dirty; after 2 s fake clock DXGI recreated and used); `TestSwitching_DXGIUnavailableUsesGDI`; opt-in `TestDXGI_Real` (`RC_DESKTOP_TESTS=1`: open monitor 0, Next returns an image sized to the monitor).
- [ ] **Step 2–4:** RED → implement → GREEN (run the opt-in test once locally; read-only capture into memory; paste output).
- [ ] **Step 5: Commit** `feat(screen): DXGI capture with GDI fallback for the secure desktop`.

### Task 4: Live input kinds and held-key tracking

**Files:** Modify `internal/desktop/desktop.go`, `input_windows.go` (buildInputs); Create `internal/desktop/inputsession.go`; Test `inputsession_test.go`, `input_windows_test.go`

**Interfaces — Produces:**
- `InputEvent` gains `Scan uint16` (`json:"scan,omitempty"`) and `Ext bool` (`json:"ext,omitempty"`); new kinds `mousedown`, `mouseup` (Button, X, Y), `keydown`, `keyup` (Scan, Ext). buildInputs: mouse down/up = move + one button flag; key = `KEYEVENTF_SCANCODE` (+`KEYEVENTF_EXTENDEDKEY` when Ext, +`KEYEVENTF_KEYUP` for keyup). Scan 0 → error.
- `NewInputSession(d Desktop) *InputSession`; `Apply(ctx, InputEvent) error` (tracks held buttons and scan codes; a repeated keydown doesn't double-count); `ReleaseAll(ctx) error` (keyup for every held key in reverse press order, then mouseup for held buttons at the last known position; held set empty afterwards).

- [ ] **Step 1: Failing tests:** `TestBuildInputs_MouseDownUp`, `TestBuildInputs_ScanCodeExtendedKeyUp`; `TestInputSession_ReleaseAllReverseOrder` (keydown shift, keydown A, mousedown left → ReleaseAll sends keyup A, keyup shift, mouseup left); `TestInputSession_KeyupRemovesHeld`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(desktop): live input kinds and held-key release`.

### Task 5: Clipboard, the Live interface, agent stream endpoints

**Files:** Create `internal/clipboard/clipboard.go`, `clipboard_windows.go`, `clipboard_other.go`, `internal/desktop/live.go`; Modify `internal/desktop/agent.go`, `local_windows.go`, `local_other.go`; Test `internal/desktop/agent_live_test.go`

**Interfaces:**
- Consumes: Tasks 2–4.
- Produces:
  - `clipboard.Get() (string, error)` / `Set(text string) error` (CF_UNICODETEXT; open with a message-only window `HWND_MESSAGE` as owner; ≤ 1 MB, larger → `ErrTooLarge`); tests inject via the `desktop` layer, never the real clipboard.
  - `type Live interface { Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error); InputStream(ctx context.Context) (io.WriteCloser, error); ClipboardGet(ctx context.Context) (string, error); ClipboardSet(ctx context.Context, text string) error }` — `Close` on the input writer ends the session (the far end releases held input).
  - Agent routes: `GET /stream?monitor&fps&quality` (runs `screen.Stream` with `screen.OpenCapturer`, on the input desktop), `POST /input/stream` (JSON lines → `InputSession.Apply`; on EOF, error or ctx done → `ReleaseAll`; ≤ 64 KiB per line), `GET /clipboard` → `{"text"}`, `PUT /clipboard` `{"text"}`. Capturer/clipboard are injectable in `ServeAgent` (options struct) for tests.
  - `AgentClient` and `Local` implement `Live` (Local in-process via `io.Pipe`). `screen.Options` arrives as query values.
  - `Desktop` gains `Thumbnail(ctx context.Context, monitor, maxw int) ([]byte /*JPEG q70*/, Rect, error)` — captured, scaled (box filter of your own or `golang.org/x/image/draw` ApproxBiLinear; no cgo) and encoded where the screen is, so only ~20 KB crosses the network; agent route `GET /thumbnail?monitor&maxw`; implemented by `Local` and `AgentClient`; update existing fakes.

- [ ] **Step 1: Failing tests** (test pipe, fake capturer/clipboard/desktop): `TestAgentStream_RoundTrip` (client reads H then F with the fake's tiles); `TestAgentInputStream_ReleasesOnDisconnect` (send keydown shift + mousedown left, close the client's connection without Close → fake desktop receives keyup shift and mouseup left); `TestAgentClipboard_GetSet`; `TestAgentThumbnail_MaxWidthJPEG` (fake 1920×1080 → JPEG 320×180).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(desktop): live stream, input stream and clipboard over the agent`.

### Task 6: Peer routes, client and service wiring

**Files:** Create `internal/peerapi/live.go`; Modify `internal/peerapi/server.go`, `internal/service/service.go` (`WithLive`), `internal/cli/service.go` (service mode passes the AgentClient as Live), `internal/testenv` (default nil Live); Test `internal/peerapi/live_test.go`, `internal/localapi/live_proxy_test.go`

**Interfaces:**
- Produces:
  - `Server.Live desktop.Live` (nil → 503 `unavailable`). Member-only, audited routes: `GET /v1/screen/stream?monitor&fps&quality` (400 on bad options; copies the Live stream to the response with flush after every write; audit entry at start and at end with `monitor, fps, quality, duration_s, bytes`), `POST /v1/input/stream` (copies the request body into `Live.InputStream`, closes it at end; 204; audit start/end with `events, duration_s`), `GET /v1/clipboard` → `{"text"}`, `PUT /v1/clipboard` `{"text"}` (≤ 1 MB; audit `text_len` only), `GET /v1/thumbnail?monitor&maxw` (`image/jpeg`, `X-RC-Rect`; maxw 64–1920, default 320; uses `Desktop.Thumbnail`; not audited per request — it polls).
  - Client: `ScreenStream(ctx, o screen.Options) (io.ReadCloser, error)`, `InputStream(ctx) (io.WriteCloser, error)` (request body from an `io.Pipe`), `ClipboardGet(ctx) (string, error)`, `ClipboardSet(ctx, text string) error`, `Thumbnail(ctx, monitor, maxw int) ([]byte, desktop.Rect, error)`.
  - `service.WithLive(desktop.Live)`; default `desktop.NewLocal()` (Local implements Live); service mode passes the AgentClient to both `WithDesktop` and `WithLive`; testenv defaults Live to nil.

- [ ] **Step 1: Failing tests:** `TestScreenStream_OverPeer` (fake Live; frames arrive incrementally — the first F is read before the fake finishes); `TestScreenStream_BadOptions400`; `TestInputStream_OverPeerClosesFarEnd` (client closes → fake Live's writer closed); `TestClipboard_NotInAudit` (log has `text_len`, not the text); `TestLiveThroughLocalProxy` (two testenv nodes: `/m/<other>/v1/screen/stream` through the pipe proxy delivers the first frame before the stream ends); `TestNilLive503`; `TestThumbnail_OverPeer` (fake Desktop → JPEG + `X-RC-Rect`, maxw out of range → 400).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(peerapi): live screen, input and clipboard routes`.

### Task 7: Ctrl+Alt+Del

**Files:** Create `internal/sas/sas_windows.go`, `sas_other.go`; Modify `internal/peerapi/live.go`, `internal/winsvc/install.go` + `install_windows.go` (policy), `internal/config` (`SASPolicyPrev`), `internal/cli/desktop.go` (`rc key … ctrl+alt+del`); Test `internal/peerapi/sas_test.go`, `internal/winsvc/install_test.go`, `internal/cli/system_e2e_test.go`

**Interfaces — Produces:**
- `sas.Send() error` → `sas.dll!SendSAS(FALSE)`. `Server.SAS func() error` (nil → 503 code `not_service`, "Ctrl+Alt+Del needs the installed service"); `POST /v1/sas` → 204, member-only, audited. Client `SAS(ctx) error`. Service mode sets `Server.SAS = sas.Send` (option `service.WithSAS`).
- Policy `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System\SoftwareSASGeneration` (DWORD). Env gains `SASPolicy() (v uint32, exists bool, err error)`, `SetSASPolicy(v uint32) error`, `DeleteSASPolicy() error`. Install: missing or 0 → set 1; 2 → set 3; 1 or 3 → leave. Record the previous state once in `cfg.SASPolicyPrev` (`sas_policy_prev`: -1 = absent, else the value; only if not already recorded). Uninstall restores it (delete when -1). Status gains `sas_ok`.
- CLI: `rc key <m> ctrl+alt+del` (any order/case of the three) calls `/v1/sas` instead of `/v1/input`.

- [ ] **Step 1: Failing tests:** `TestSAS_CallsFunc`, `TestSAS_NotService503`; `TestInstall_SetsSASPolicy` (absent → 1, prev -1; 0 → 1, prev 0; 2 → 3; 1 untouched; re-install doesn't overwrite prev); `TestUninstall_RestoresSASPolicy`; `TestCLI_KeyCtrlAltDelUsesSAS`.
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat: Ctrl+Alt+Del via SendSAS, policy set by install`.

### Task 8: Viewer back end and program

**Files:** Create `internal/viewer/server.go`, `settings.go`, `theme_windows.go` (+`_other`), `node.go`, `launch.go`, `window_windows.go` (+`_other`), `cmd/rcviewer/main_windows.go`, `main_other.go`, `internal/viewer/ui/index.html` (placeholder page); Test `internal/viewer/server_test.go`, `settings_test.go`, `api_test.go`

**Interfaces — Produces:**
- `type Options struct{ Cfg config.Config; Settings *Settings; Launch Launcher; ThemeReader func() (light bool, err error) }`; `NewServer(Options) (*Server, error)`; `(*Server) Start() (url string, err error)` (127.0.0.1:0; token; URL `http://127.0.0.1:<port>/?t=<token>`); `Close() error`; `Handler() http.Handler` (for tests).
- Auth per Global Constraints: `?t=` matching token → set cookie, 302 to the same path without `t`; otherwise cookie must match (`subtle.ConstantTimeCompare`) and Host must equal `127.0.0.1:<port>`.
- `type Node struct` (pipe client via `localapi.Dial`; `Client(machine) *peerapi.Client` like the CLI's `n.client`).
- `LoadSettings(path string) (*Settings, error)` / `Save() error`; fields `Theme` ("system"|"light"|"dark"), `Quality`, `FPS`, `Windows map[string]Rect`; default path `%APPDATA%\RigControl\viewer.json`; corrupt file → defaults + keep a `.bak`.
- `type Launcher interface{ Open(args ...string) error }` (real: start `os.Executable()` detached, no console).
- `type Window interface{ Run(url, title string, w, h int) error }` (go-webview2; WebView2 runtime missing → MessageBox "RigControl Viewer needs the Microsoft Edge WebView2 Runtime — get it from microsoft.com/edge/webview2" and exit 1).
- API: `GET /api/settings`, `PUT /api/settings`, `GET /api/theme` → `{"theme":"light|dark"}` (resolved), `GET /api/machines` (from `/local/machines`: name, online, self), `POST /api/open {"window":"session|files","machine"}` → Launcher.
- `rc-viewer.exe [--session <machine> | --files] [--data-dir d] [--pipe p]`; default = main window.

- [ ] **Step 1: Failing tests:** `TestServer_RejectsWithoutToken`; `TestServer_TokenURLSetsCookie`; `TestServer_RejectsForeignHost` (Host `localhost:<port>` or `evil.test` → 403); `TestSettings_RoundTripAndCorruptFile`; `TestAPI_Machines` (testenv node); `TestAPI_OpenLaunches` (fake launcher gets `--session astrorig`); `TestTheme_FollowsSystem` (injected reader).
- [ ] **Step 2–4:** RED → implement → GREEN; `GOOS=linux go build ./...` green (cmd/rcviewer other-OS main prints "rc-viewer runs on Windows only").
- [ ] **Step 5: Commit** `feat(viewer): back end, settings and window shell`.

### Task 9: Main window

**Files:** Create `internal/viewer/api_main.go`, `ui/theme.css`, `ui/main.html`, `ui/main.js`, `ui/common.js`; Test `internal/viewer/api_main_test.go`

**Interfaces — Produces:**
- API: `GET /api/m/{m}/info` (sysinfo), `GET /api/m/{m}/disks`, `GET /api/m/{m}/jobs`, `GET /api/m/{m}/thumb` (JPEG via client `Thumbnail(ctx, -1, 320)`), `POST /api/m/{m}/power {"action"}` (requires `"confirm":true`, else 400).
- UI per spec §7 look C and `.superpowers/brainstorm/viewer-main-window.html` option C: PC list (name, status line = logged-in user or "logon screen" / "offline", online dot), right panel (thumbnail, buttons Full control / View only / Files / Info / Power, disks with free-space bars, running transfers with progress), title-bar theme switch (System/Light/Dark). Info opens a panel with OS, version, uptime, CPU load, RAM, logged-in user, monitors and RigControl version (from `/api/m/{m}/info`). There is no Terminal button (Plan 4). Polling: machines 5 s, selected PC's info/disks/jobs 5 s, thumbnail 5 s; all paused while `document.hidden`. Power opens a confirm dialog naming the PC and action. Colours only from `theme.css` tokens (light + dark sets from `.superpowers/brainstorm/themes/viewer-themes.html`).

- [ ] **Step 1: Failing tests:** `TestAPI_ThumbIsSmallJPEG` (testenv node with fake Desktop), `TestAPI_PowerNeedsConfirm` (fake power never called without confirm), `TestAPI_InfoDisksJobs`, `TestUI_AssetsServed` (main.html, theme.css, main.js → 200 with correct content types; theme.css defines both `[data-theme=light]` and `[data-theme=dark]`).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(viewer): main window`.

### Task 10: Session window

**Files:** Create `internal/viewer/api_session.go`, `ui/session.html`, `ui/session.js`, `ui/frames.js`, `ui/keys.js`; Test `internal/viewer/api_session_test.go`

**Interfaces:**
- Consumes: Task 6 client, Task 7 SAS, `internal/clipboard`.
- Produces:
  - `MapNormalized(nx, ny float64, r desktop.Rect) (x, y int)` = `r.X + round(nx*(r.W-1))`, same for y, nx/ny clamped to [0,1].
  - API: `GET /api/m/{m}/stream?monitor&fps&quality` (passes `ScreenStream` bytes through with flush; `Content-Type: application/x-rc-frames`); `POST /api/m/{m}/input` body `{"monitor":N,"events":[{kind,nx,ny,button,scan,ext,delta}]}` → maps to absolute `InputEvent`s and writes them to one persistent node `InputStream` per session (opened on first batch); `POST /api/m/{m}/input/close` closes it (used on switch to View only and on hide); the server's `Close()` closes it too; `POST /api/m/{m}/clipboard/push` (local `clipboard.Get` → `ClipboardSet`), `POST /api/m/{m}/clipboard/pull` (reverse); `POST /api/m/{m}/sas`; local clipboard injectable for tests.
  - UI: toolbar Control / View only, Ctrl+Alt+Del, Win, Alt+Tab, Clipboard ⇄ (auto on focus/blur, toggle), Monitor ▾, Quality ▾, FPS ▾, Fit / 1:1, Full screen; status bar fps, kbit/s, monitor size. `frames.js` parses the stream from `fetch().body.getReader()`; tiles painted with `createImageBitmap(new Blob([bytes],{type}))` at (x,y) on a canvas sized to the monitor. Mouse → normalized position within the canvas's displayed box (works at any CSS zoom / DPI); mousemove coalesced to one per animation frame; batches sent every 16 ms. `keys.js`: `KeyboardEvent.code` → [scan, ext] table (full 104-key US layout incl. numpad and navigation keys); `preventDefault` while the canvas has focus. View only sends nothing. On `visibilitychange` hidden: abort the stream and `input/close`; on visible: reconnect. Reconnect with backoff 1 → 10 s after a dropped stream, showing "reconnecting…".

- [ ] **Step 1: Failing tests:** `TestMapNormalized_MultiMonitor` (rect {-3840,0,3840,2160}: (0,0) → (-3840,0); (1,1) → (-1,2159); (0.5,0.5) → (-1920,1080) ±1); `TestSession_StreamPassthrough` (testenv node + fake Live: browser-side reader gets the fake's bytes unchanged); `TestSession_InputMapsAndForwards` (two batches → fake Live receives absolute events in order, over one input stream); `TestSession_CloseEndsRemoteInput` (server Close → fake Live's input writer closed); `TestSession_ClipboardPushPull` (injected local clipboard + fake Live).
- [ ] **Step 2–4:** RED → implement → GREEN. **Step 5: Commit** `feat(viewer): live session window`.

### Task 11: File manager window

**Files:** Create `internal/xfer/copy.go`, `internal/viewer/api_files.go`, `ui/files.html`, `ui/files.js`; Modify `internal/cli/transfer.go` (use `xfer.Copy`); Test `internal/xfer/copy_test.go`, `internal/viewer/api_files_test.go`

**Interfaces — Produces:**
- `xfer.Copy(ctx context.Context, n NodeAPI, src rpath.Path, dstMachine, dstDir string, o Options) (*jobs.Job, error)` — the exact job `rc cp` submits today (pull job on the destination), extracted from `internal/cli/transfer.go`; the CLI calls it; existing CLI transfer tests stay green unchanged. (`NodeAPI` = the small interface both the CLI node and `viewer.Node` satisfy: `Client(machine) *peerapi.Client` plus self-name resolution.)
- API: `GET /api/fs/{m}/disks`, `GET /api/fs/{m}/list?path=`, `POST /api/fs/{m}/mkdir {"path"}`, `POST /api/fs/{m}/rename {"from","to"}`, `POST /api/fs/{m}/delete {"path","recursive","confirm":true}` (400 without confirm), `POST /api/copy {"from":{"machine","path"},"to":{"machine","dir"}}` → job JSON, `GET /api/jobs?machines=a,b` (merged list, newest first).
- UI: two panes (machine selector incl. this PC, drive buttons, path box, up, refresh, new folder, rename, delete with confirm dialog, list name/size/modified, double-click opens folders); Copy → / ← buttons and dragging rows between panes start a copy; queue at the bottom with progress bars from job progress, cancel button.

- [ ] **Step 1: Failing tests:** `TestXferCopy_SameJobAsCLI` (spec submitted equals the CLI's for the same args); `TestFilesAPI_ListMkdirRename` (testenv node, temp dir); `TestFilesAPI_DeleteNeedsConfirm`; `TestFilesAPI_CopyBetweenNodes` (two testenv nodes in a group: file arrives with the same SHA-256).
- [ ] **Step 2–4:** RED → implement → GREEN (full `go test ./... -count=1`, CLI transfer tests unchanged). **Step 5: Commit** `feat(viewer): two-pane file manager`.

### Task 12: Packaging and install

**Files:** Create `build.ps1`; Modify `internal/winsvc/install.go`, `install_windows.go`, `internal/cli/serviceinstall.go`; Test `internal/winsvc/install_test.go`

**Interfaces — Produces:**
- `build.ps1 [-Version 0.3.0]`: `go build -ldflags "-X rigcontrol/internal/peerapi.Version=$Version" -o rc.exe ./cmd/rc` and the same plus `-H=windowsgui` → `rc-viewer.exe`.
- Install: if `rc-viewer.exe` sits next to the installing `rc.exe`, copy it to the install dir (temp + rename, like rc.exe) and create the Start-menu shortcut `%ProgramData%\Microsoft\Windows\Start Menu\Programs\RigControl Viewer.lnk` → install dir `rc-viewer.exe`; if absent, a warning step "viewer not found next to rc.exe — copy rc-viewer.exe there and run install again". Env gains `CreateShortcut(lnk, target string) error` / `RemoveShortcut(lnk string) error` (real: PowerShell `WScript.Shell` `CreateShortcut` run with `CREATE_NO_WINDOW`). Uninstall removes the shortcut; the uninstall note about the Program Files folder now mentions both exes. Status gains `viewer_ok`.

- [ ] **Step 1: Failing tests:** `TestInstall_CopiesViewerAndShortcut`, `TestInstall_WarnsWhenViewerMissing`, `TestUninstall_RemovesShortcut`, `TestStatus_ViewerOK`.
- [ ] **Step 2–4:** RED → implement → GREEN; run `./build.ps1 -Version 0.3.0-dev` once and confirm both exes are produced (do not run install).
- [ ] **Step 5: Commit** `feat: install the viewer with a Start-menu shortcut`.

### Task 13: Docs and hardware checklist

**Files:** Modify `README.md`, `docs/manual-test-checklist.md`, `docs/superpowers/plans/2026-12-04-plan1-followups.md`

- [ ] **Step 1: README:** "The viewer" section — build with `build.ps1`, install puts it in the Start menu, main window, session window (Control / View only, Ctrl+Alt+Del, clipboard behaviour, quality/fps, monitor selector), file manager; `rc key <m> ctrl+alt+del`; what install changes (SAS policy) and that uninstall restores it. Known limitations: terminal in Plan 4, no H.264, one monitor at a time live, viewer not carried by `rc update`.
- [ ] **Step 2: Checklist "Viewer" group** (command/action + expected): Start-menu shortcut opens the main window in the Windows theme; theme switch persists; thumbnail of AstroRig refreshes and stops when minimised (Task Manager network graph flat); full control on AstroRig at 10 fps Balanced with NINA + PHD2 running → rig CPU for `rc.exe` agent ≤ 10 % (Task Manager), no throttling over 30 min; same over Wi-Fi: picture lags but input stays responsive; drag a NINA panel; hold Shift and close the viewer → nothing stuck on the rig; logon screen live after reboot, type password, Enter; UAC prompt visible and clickable; Ctrl+Alt+Del button opens the security screen; clipboard both ways; 4K-at-150 % monitor left of primary: click accuracy on a 1-px target; file manager copy AstroRig D:\ → this PC with progress, cancel, delete with confirm; view only sends no input.
- [ ] **Step 3:** Follow-ups: add a "Plan 3 deferred" section from the ledger's deferred minors.
- [ ] **Step 4: Run** `go vet ./...`, `GOOS=linux go vet ./...`, `go test ./... -count=1` → PASS.
- [ ] **Step 5: Commit** `docs: viewer README and checklist`.
