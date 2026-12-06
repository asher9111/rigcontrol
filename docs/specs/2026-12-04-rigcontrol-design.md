# RigControl — design

Date: 2026-12-04 · Status: approved by owner 2026-12-04
Working name "RigControl" (`rc` on the command line) is a placeholder — *builder's call / easy to rename*.

## 1. Intent — why this exists

The owner runs several Windows PCs on a home LAN, one of which drives an astrophotography rig
(imaging software such as NINA, guiding, ASCOM drivers — all Windows GUI apps). Today they use
Radmin for remote control and Windows file sharing (SMB) for moving files. Problems:

- **Windows file sharing is unreliable** for them: transfers fail/stall, and network logins/passwords
  keep causing trouble. Moving a night's worth of FITS frames (tens of GB) off the rig should be boring.
- **Radmin is old**, lacks features, and the owner does not trust its security. A tool they built
  themselves, whose code they can read, is more trustworthy to them.
- **Radmin has no CLI.** The owner wants to be able to say to Claude: *"go get last night's files
  from AstroRig and calibrate them"* — and have Claude do it end-to-end. That requires every
  capability (find machines, list disks, transfer files, run commands, see/click the screen) to be
  available from a scriptable command line with machine-readable output.

What the owner likes about Radmin and wants kept: its **look and feel** and its model of a
**privileged service on each PC** (installed once with admin rights) plus a viewer.

Success looks like:
1. From any PC with RigControl, the owner (or Claude) sees every RigControl PC on the LAN and **all
   disks on each**.
2. Pulling a night's frames from the rig is reliable: resumes after network drops, verifies every
   file, never leaves a silently corrupt frame.
3. Claude can drive the rig from the CLI: list/pull files, run programs (e.g. a calibration script),
   take a screenshot to check NINA, click/type to deal with a dialog.
4. (Stage 2) A Radmin-like desktop viewer with live screen control and a file manager.

## 2. Goals, non-goals, anti-goals

**Goals**
- Windows service on every PC; reachable after reboot before anyone logs in (rig reboots after
  power cuts / Windows Update).
- Can see and interact with the logon screen and UAC prompts (secure desktop), like Radmin.
- Machine discovery on the LAN; manual add by IP/hostname as fallback.
- Disks and file operations across all machines, including copying **machine A → machine B directly**.
- Robust, resumable, verified file transfer.
- Remote command execution, process list/kill, system info, reboot/shutdown.
- Screenshot + mouse/keyboard input from the CLI (for Claude), live screen in the viewer (stage 2).
- Every CLI command supports `--json` output with a stable schema.
- Security the owner can trust: modern encryption, key-based identity, no passwords on the wire,
  LAN-only, audit log.

**Non-goals**
- Access over the internet / NAT traversal / relay servers.
- macOS / Linux support (all owner PCs are Windows — *assumption, owner did not object*). Exception
  kept possible for later: a files-only Linux build for a future NAS (§6.1).
- Voice chat, video-grade screen smoothness, gaming.
- Auto-update infrastructure.
- Doing the astro calibration itself — that stays in the owner's processing software (Siril,
  PixInsight, …). RigControl only moves files and runs that software.

**Anti-goals (failure even if it "works")**
- Anything listening on or reachable from the internet.
- Password-based auth or anything resembling Windows network logins.
- A transfer that reports success while a file is truncated/corrupt.
- Disturbing an imaging session: the service must be light when idle (≈0% CPU, small RAM) and file
  transfers must not starve the rig's own disk writes (see throttling, §6.4).
- Opaque behaviour — the owner should be able to read and understand the code.

## 3. Constraints

- Windows 10/11 x64. Install requires admin (accepted by owner).
- Single self-contained executable, no runtime to install (keeps the rig PC uncluttered).
- Language: **Go** (my call: single static `.exe`, good Windows syscall access, strong stdlib TLS/HTTP2).
  Go is **not yet installed** on the dev machine — needs installing before implementation.
- Unsigned executables that do remote control are likely to be flagged by Defender/SmartScreen;
  the owner may need to add an exclusion. Document this in the README.

## 4. Approaches considered

| | Approach | Trade-off |
|---|---|---|
| A | One custom program, viewer in a browser tab | Least client work; browser tab is not the Radmin feel the owner wants |
| B | Custom program + existing VNC server for screen | Faster smooth screen; two programs/password sets per PC; screen not under our control |
| **C — chosen** | One custom program: privileged service + **native-style desktop viewer window** + CLI | Most work; matches Radmin model the owner likes; everything under owner's control |

Owner picked **C**.

**Scope (owner decision):** build **both** the service + CLI and the viewer window in this project —
the owner still has Radmin meanwhile, so a longer wait before first use is fine. Internally the
service + CLI is built first (the viewer sits on top of it), but the deliverable includes both.
- **Part 1 — service + CLI.** Discovery, pairing, disks, files, exec, processes, sysinfo, power,
  screenshot, input.
- **Part 2 — viewer window.** Address book, full control / view only, file manager window, terminal.
  Look decided with the owner via mockups during design.

## 5. Architecture

One binary, `rc.exe`, with roles chosen by subcommand:

```
                 ┌──────────────── PC "AstroRig" ────────────────┐
  rc (CLI) ──pipe──► rc service (LocalSystem, session 0)          │
                 │      │  ▲  mTLS / HTTP2 :47800  ◄────────────── other PCs
                 │      │  │  UDP discovery :47801                │
                 │      ▼  │                                      │
                 │   rc agent (SYSTEM token, in active console     │
                 │            session: capture, input, user exec)  │
                 └──────────────────────────────────────────────┘
```

- **`rc service`** — Windows service, LocalSystem, auto-start. Owns the machine identity key, listens
  for peers, answers discovery, does file I/O, spawns the session agent, writes the audit log.
  Also makes **outbound** connections on behalf of the local CLI (so the private key is only ever
  readable by SYSTEM).
- **`rc agent`** — helper launched by the service into the active console session using a duplicated
  SYSTEM token with its session ID set (the standard technique remote-control tools use). Running as
  SYSTEM inside the user session lets it switch to the Winlogon/secure desktop for the logon screen
  and UAC. Handles screen capture, input injection, and launching processes as the logged-in user.
  The service re-spawns it on session change (logon/logoff/fast user switch/RDP) via WTS notifications.
  Talks to the service over a private named pipe.
- **`rc` CLI** — runs as the user, talks to the **local** service over a named pipe
  `\\.\pipe\rigcontrol` whose ACL allows Administrators and users added at install time. The service
  executes the request locally or forwards it to the target peer.
- **`rc viewer`** (stage 2) — GUI, also goes through the local service.

**Screen capture**: DXGI Desktop Duplication on the normal desktop; GDI BitBlt fallback (needed on the
secure desktop and in some VMs). Multi-monitor aware.
**Input**: `SendInput` from the agent on the current input desktop.

## 6. Components (stage 1)

### 6.1 Identity, pairing and trust
- Each install generates an **Ed25519 key pair** and self-signed certificate on first start, stored in
  `C:\ProgramData\RigControl\` with ACL restricted to SYSTEM + Administrators.
- **Household trust group** (my call, so N machines don't need N² pairings):
  - First machine: `rc group create` → creates a group CA key.
  - Joining a machine: on a **CA-holding** member run `rc pair --code` → shows a one-time 8-character
    code valid 10 minutes, max 3 attempts. On the new machine run `rc join <host> <code>`. The code
    authenticates the exchange (HMAC over both certificate fingerprints); the CA holder signs the
    newcomer's certificate. **The CA key is not handed out** (my call, after builder review: if every
    member held it, a revoked machine could sign itself a new certificate and walk back in).
  - The CA key lives on the machine that created the group; `rc promote <machine>` can copy it to one
    more trusted machine as a backup admin. Ordinary members can use every feature but cannot admit
    new machines.
  - `rc revoke <machine>` adds the fingerprint to a signed revocation list that members gossip to each
    other; a revoked non-CA member is locked out for good. Revoking a CA holder requires `rc group rekey`
    (new CA, re-pair members) — documented as the rare, heavy case.
- All connections are **mutual TLS 1.3**; a peer is accepted only if its cert chains to the group CA
  and is not revoked. No passwords anywhere.
- **Single user (owner decision):** the owner is the only person using these PCs. Every group member
  has full rights on every other member, and the local pipe admits Administrators plus the installing
  user. No per-user roles, no impersonation. The service does file I/O as SYSTEM.
- **Network drives:** transfers work on the PC's own disks (fixed and removable). Mapped network
  drives are listed by `rc disks` for information only, marked "network, not transferable".
- **NAS, later (owner has none yet but plans to buy one):** the intended path is to run `rc` **on the
  NAS itself** as a headless, files-only Linux peer (most NAS models run Docker), so the NAS joins
  the group and uses RigControl's own transfers instead of Windows file sharing, which the owner wants
  to avoid. Not built now. **Design constraint for now:** keep Windows-only code (service control,
  session agent, capture, input, power, disks) behind interfaces in its own packages, so the trust,
  network, file, transfer and job code also builds for Linux. A cross-compile check (`GOOS=linux`) of
  those packages runs in the tests.

### 6.2 Network and discovery
- Peer API: **HTTP/2 over mTLS on TCP 47800** (my call — stdlib, multiplexed, streaming bodies, easy
  resume via ranges). Port configurable.
- **LAN-only**: the service refuses connections from non-private addresses (allows RFC1918, link-local,
  loopback, plus an explicit allowlist in config). Installer adds Windows Firewall rules scoped to
  "Local subnet", for every network type (Domain, Private and Public: Windows' label for the network
  does not matter, the pairing and certificates keep strangers out; rules from before 0.3.4 are widened
  when the service starts). A viewer on a PC in no group that finds no other PC says "Looking..." for
  about 10 s, then lists what to check in plain words (this PC's address and version, same router, guest
  Wi-Fi, an antivirus firewall; first, when /local/self's `firewall_ok` is false, that the rules are missing).
- Discovery: UDP broadcast on 47801; members answer with a beacon signed by their key (name, fingerprint,
  addresses, port, version). Unsigned / non-member beacons are shown only as "unpaired RigControl found".
- Known peers cached in config with last-known address; `rc add <ip-or-host>` for networks where
  broadcast is blocked.
- Machine names default to the Windows computer name; `rc rename` sets a friendly alias (e.g. `astrorig`).

### 6.3 CLI shape
Path syntax `machine:path`, local paths without prefix (`C:\..` is local; a drive letter alone is never
treated as a machine name).

```
rc machines                         # discovered + paired, online status, address, version
rc disks [machine]                  # letter, label, type (fixed/removable/network), FS, free/total
rc ls machine:D:\NINA\2026-12-03 [--glob "*.fits"] [--newer 18h] [-r]
rc stat machine:path
rc pull machine:remote local        # files or folders
rc push local machine:remote
rc cp astrorig:D:\NINA\x  workpc:E:\Astro\x   # direct A→B, data does not pass through the caller
rc mkdir / mv / rm (rm requires --yes)
rc exec machine [--as user|system] [--cwd dir] [--timeout 30m] -- command args...
rc ps machine [--name nina]         # pid, name, user, cpu, mem, start time
rc kill machine pid|--name x
rc info machine                     # OS, uptime, CPU/RAM load, logged-in user, monitors, rc version
rc screenshot machine [--monitor N] [-o file.png]
rc click machine X Y [--right|--double]   rc move / rc scroll / rc type "text" / rc key ctrl+s
rc power machine reboot|shutdown|logoff [--yes]
rc log machine [--since 24h]        # audit log
rc service install|uninstall|status
```
- **Jobs** (my call, after builder review — Claude's shell commands time out after minutes, laptops
  sleep, a night's transfer can take an hour, and NINA never "finishes"): transfers, `cp` and `exec` run
  as **jobs owned by the service** that executes them, with an ID, persisted state and a stored output
  log. The CLI follows the job by default and prints live progress; Ctrl+C or a dropped connection
  detaches without stopping it. `--detach` returns the job ID immediately.
  `rc jobs [machine]`, `rc wait <job>`, `rc output <job> [--follow]`, `rc cancel <job>`.
  Interrupted transfer jobs resume after a service restart/reboot. Finished jobs kept 7 days.
  `rc start machine -- program` launches a GUI program in the user session and returns at once.
- **Remote update** (my call, after builder review — otherwise every fix means a visit to each PC):
  `rc update <machine|--all>` pushes the caller's own `rc.exe` over the authenticated group channel,
  verified by SHA-256; only group members can push. The service stages it, a helper swaps the binary and restarts the
  service, and rolls back if the new service doesn't come up and answer within 60 s. Never automatic.
  Since 0.3.6 it then sends the `rc-viewer.exe` next to the caller's `rc.exe` (`POST /v1/update/viewer`,
  same checks): the node puts it in place at once, moving a running viewer's file aside (Windows allows
  renaming a running exe), so open viewer windows keep the old one until reopened. Nothing restarts.
- Human-readable tables by default, `--json` everywhere (stable field names, one JSON document per
  command; long operations emit JSON-lines progress events with `--json`).
- Exit codes: 0 ok, 1 error, 2 usage, 3 machine unreachable, 4 partial transfer failure.
- `exec` streams stdout/stderr live and returns the remote exit code. `--as user` (default) runs in the
  logged-in user's session via the agent (astro tools need the user profile); fails clearly if nobody is
  logged in. `--as system` runs as LocalSystem in session 0.
- `screenshot` coordinates match `click` coordinates (virtual-desktop pixels), so Claude can look then act.

### 6.4 File transfer
- Chunked streaming over HTTP/2; resume using HTTP ranges against a `.rcpart` temp file, renamed into
  place only after verification.
- Integrity: **SHA-256 per file**, computed by the sender while reading and verified by the receiver;
  mismatch → retry the file (up to 3), then report failure. Never leave a final-named file that failed.
- Folder transfers: preserve relative structure and modification times; skip-if-identical (size + mtime,
  `--checksum` for full compare); N files in parallel (default 4).
- Auto-retry with backoff on connection loss, resuming partial files.
- `--limit 50MB/s` bandwidth cap and **low I/O priority** on the sending side by default for the rig
  (configurable per machine) so imaging writes are not disturbed.
- Long paths (`\\?\`) and Unicode file names supported. Files locked by another process (e.g. frame being
  written) are reported, not silently skipped.

### 6.5 Audit log
- JSON-lines at `C:\ProgramData\RigControl\audit.log`, rotated (10 MB × 5). Records: connections
  (peer, fingerprint), pairing/revocation, every command with arguments, file ops with paths and sizes,
  exec command lines, input/screenshot sessions (start/stop, not every keystroke).

## 7. Stage 2 — viewer

Radmin-like desktop app on top of the node: address book of machines (the group, online state), per-machine
modes **Full control / View only / Files / Info / Power** (Terminal moves to Plan 4). Two-pane file
manager able to copy between any two machines. Live screen with mouse and keyboard, clipboard,
monitor switching, Ctrl+Alt+Del.
**Look (owner decision): direction C, "control panel".** Main window: PC list on the left (name, status
line, online dot). The right panel shows the selected PC: live screen thumbnail, action buttons, every
disk with a free-space bar, and running transfers with progress. Mockups in `.superpowers/brainstorm/`
(viewer-main-window.html, viewer-session-and-files.html).
**Themes (owner request 2026-12-04, "I often use it at night"):** every viewer window supports **Light**
and **Dark**, switched from the title bar and remembered. The default follows Windows' app light/dark
setting. No red night mode (owner decision). All colours come from theme tokens (CSS variables), never
hard-coded per element. Mockup: `.superpowers/brainstorm/themes/viewer-themes.html`. The CLI prints no
colours, so it follows the console's own theme.
**Main target hardware (owner, 2026-12-04):** the rig is a **MeLE 4C fanless mini PC** (Intel N100) running NINA and PHD2 with ASCOM devices. Its
CPU is shared with NINA, the camera and plate solving, and fanless boxes throttle when hot, so the live
screen must stay light: send only changed regions, cap the frame rate, stop when nobody is looking,
and never queue stale frames on a slow (Wi-Fi) link.

### 7.1 Design (my calls, owner said "just dive in")
- **Program:** a separate `rc-viewer.exe` (Windows GUI subsystem, no console flash) installed next to
  `rc.exe`, with a Start-menu shortcut made by `rc service install`. Each window (main, one session per
  machine, file manager) is its own `rc-viewer.exe` process — simple and isolated.
- **Toolkit:** WebView2 (ships with Windows 10/11) driven from Go by `github.com/jchv/go-webview2`
  (pure Go, no cgo, no Node/npm toolchain). Replaces the earlier Wails pick: Wails needs its own CLI and
  a JS build chain for little gain here. UI = plain HTML/CSS/JS embedded in the binary (no framework).
- **Back end:** each viewer process runs a tiny HTTP server on **127.0.0.1, random port**, guarded by a
  random per-process token; the WebView loads from it. The back end talks to RigControl only through
  the local node's pipe (same trust and owner checks as the CLI) — never directly to peers.
- **Live screen path:** rig agent captures → service → peer mTLS stream → local node `/m/<machine>/…`
  proxy → viewer back end → browser canvas. One HTTP request carries the frame stream (binary,
  length-prefixed messages), a second long-lived request carries input. The service and proxies copy
  frame bytes without decoding them.
- **Capture:** DXGI Desktop Duplication per monitor (cheap, reports dirty rectangles). It cannot see
  the secure desktop (logon screen, UAC), so the capturer falls back to GDI with 64×64 tile diffing
  there and returns to DXGI when the normal desktop is back. **One monitor at a time** in the live view
  (a monitor selector); the CLI keeps whole-desktop screenshots.
- **Encoding:** changed regions as JPEG or PNG tiles (no H.264 for now). Presets: **Fast** (JPEG 60),
  **Balanced** (JPEG 80, default), **Sharp** (PNG). Frame rate cap 5 / **10** (default) / 20 / 30 fps (30 since 0.3.5; an older node refuses it).
  Latest-wins: while the link is busy, changes are merged and only the newest picture is sent.
  Nothing is sent while the screen is still (a keepalive every 2 s).
- **Thumbnails:** main window refreshes a small JPEG (max 320 px wide) of the selected PC every 5 s,
  and stops when the window is minimised. Session windows stop streaming while minimised.
- **Input:** the live session sends mouse down/up/move/wheel and key down/up as **scan codes** (the
  rig's keyboard layout applies), plus Win / Alt+Tab / Ctrl+Alt+Del buttons for keys a window can't
  catch. Clicks use positions relative to the shown monitor, mapped to physical pixels by the back end.
  When the input stream ends for any reason the rig releases every key and button still held.
  **View only** opens no input stream at all.
- **Clipboard:** text only (≤ 1 MB). Focusing the session window sends your clipboard to the rig;
  leaving it fetches the rig's clipboard; plus explicit buttons. Content is never logged, only length.
- **Ctrl+Alt+Del:** the service calls Windows `SendSAS`, which Windows only allows after the policy
  `SoftwareSASGeneration` is set; `rc service install` sets it to 1 (services) automatically and
  `rc service uninstall` restores the previous value. The CLI gets `rc key <m> ctrl+alt+del` too.
- **File manager:** two panes (any machine incl. this PC), drives, path box, list, new folder / rename /
  delete (with confirm), copy = the same pull job `rc cp` uses, with a transfer queue showing progress.
- **Audit:** live sessions log start/stop, duration and bytes — never keystrokes or clipboard text.
- **Settings:** `%APPDATA%\RigControl\viewer.json` (theme, quality, fps, window sizes).
- **Not in Plan 3:** terminal (Plan 4: ConPTY + a terminal pane), H.264, whole-desktop live view,
  file drag-and-drop from Explorer. (`rc update` carries the viewer since 0.3.6.)

### 7.2 Easy pairing (owner decision 2026-12-05: "Option A")

**Why:** setting up a second PC needed `rc group create`, `rc group pair` and `rc group join <ip> <code>` typed on
two PCs. Owner: "feels complicated for simple user … it should be easy to use". Everyday setup must be clicks.

**Approaches considered:** (A, chosen) the new PC asks to join and the owner approves on the main PC, both screens
showing the same short code — no typing, no security gap; (B) add from the main PC only, with a fresh install
accepting the first offer for 15 min — fully remote but anyone on the Wi-Fi could claim the PC in that window.

**Flow (what the owner sees):**
1. The setup ends by opening RigControl Viewer (its console window no longer freezes when clicked, and prints each
   install step as it happens).
2. On a PC that isn't in a group, the viewer's main window shows **"RigControl PCs on your network"** (found by
   discovery), each with a **Join** button. A PC that is itself in a group is shown by its group's main PC name.
3. Clicking **Join** shows on this PC: "Asking DESKTOP-EVR47A7 to let this PC in. Check that it shows the code
   **482 913**, then click Allow there."
4. The main PC's viewer pops up: "**LAPTOP** (192.168.0.23) wants to join your PCs. Code **482 913**.
   [Allow] [Deny]". If the main PC's viewer isn't open, the request waits up to 10 minutes and pops up when it opens.
5. Allow → the laptop asks "Did you click Allow on DESKTOP-EVR47A7 for code 482 913? [No] [Yes, join]" (confirm on both
   screens, Bluetooth-style; owner ruling after review) → the laptop is in; both viewers list each other within
   seconds. Deny, Cancel or 10 minutes → nothing changes on either PC, and the laptop says so.
6. The very first PC needs no step: it becomes the group's main PC automatically when the first PC it allowed
   confirms the join.

**How it works (my calls):**
- Discovery replies to queries gain the node's group (CA fingerprint, empty if none) and, for queriers in no group
  or in the same group, whether it holds the CA key, plus the group CA certificate, so the viewer can list "not in
  your group" PCs by their main PC; a main PC is shown only when its certificate chains to that CA. Periodic
  announcements keep the old field set (older nodes re-encode what they verify), and beacons are now
  verified over the exact bytes received. LAN-only rules unchanged.
- A new non-member peer route `POST /v1/pair/request` (LAN-only, rate-limited, one pending request per joiner key,
  at most 2 per source address and 5 per host; refused up front by a member without the CA key, naming the main
  PC) runs over TLS with both PCs' self-signed identity certs, as one full-duplex HTTP/2 stream of
  newline-delimited JSON, so every step uses the connection the code is bound to. The joiner commits to a nonce,
  the host sends its nonce, the joiner reveals its own; the 6-digit code is SHA-256 of the TLS exporter of that
  connection and both nonces. A machine in the middle ends up with two connections and two codes, and the
  commitment stops it from searching offline for TLS values that would make them equal. It can still try online
  (open host connections until one gives the joiner's code, dropping each before its reveal), one chance in a
  million per try, so tries are limited: the host issues at most 20 nonces a minute (and counts IPv6 sources per
  /64), pauses join requests for 10 minutes after 3 streams dropped before their reveal within 10 minutes (audited
  as a possible relay; the viewer can say so), and the joiner waits only 10 s for the code after revealing.
- Allow names the code the owner compared and marks the request approved; the joiner's user confirms, and only
  then does the host create its group if it has none and issue membership exactly like today's pair/join (same
  certificates, registry, OnPaired) on the same stream. Deny, Cancel or expiry deletes the request with nothing
  changed on either PC. A name picks the PC's proven main PC unless the PC itself claims the CA key; a pick by
  fingerprint is never redirected. A PC already in a group asks only with force; a PC asking to join cannot allow
  others meanwhile, and one that became a CA holder while it waited declines its own join. Every request
  (when it starts waiting and when it ends), Allow and Deny is audited.
- Approval needs the host's local pipe (installing account or an elevated admin), like every other `rc` action.
  New local routes `/local/pair/requests` (+ allow/deny); CLI equivalents `rc group requests`,
  `rc group allow <name>`, `rc group deny <name>`.
- The existing `rc group pair` / `rc group join <ip> <code>` stay for headless or scripted use.
- Residual risk (accepted): an owner who clicks Allow without comparing the codes could admit a machine racing on
  the same LAN; the popup also shows the requester's name and IP to make that unlikely.

## 8. Testing approach
- Unit tests for path parsing, trust/pairing crypto, transfer resume/verification logic.
- Integration tests running two service instances on one machine (different ports/config dirs) over
  loopback: pairing, ls/disks, pull/push with injected connection drops and corrupted chunks.
- Manual test checklist on real hardware for service/agent behaviour: reboot → reachable before logon,
  logon screen capture, UAC prompt capture/click, RDP session switching.

## 9. Left to the builder
Libraries (e.g. service wrapper, Win32 bindings), internal package layout, exact JSON field names,
config file format, port defaults, code-signing decisions, installer form (a `rc service install`
command is enough for stage 1).
