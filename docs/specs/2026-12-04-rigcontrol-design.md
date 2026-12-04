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
  loopback, plus an explicit allowlist in config). Installer adds a Windows Firewall rule scoped to
  "Local subnet".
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

## 7. Stage 2 — viewer (outline only)

Radmin-like desktop app: address book of machines (from discovery + paired list, grouped), per-machine
modes **Full control / View only / File transfer / Terminal / Power / Info**. Two-pane file manager able to
copy between any two machines. Live screen: dirty-region encoding (JPEG/PNG tiles) first; H.264 via Media
Foundation if needed. Clipboard sync, multi-monitor switching, Ctrl+Alt+Del.
**Look (owner decision): direction C, "control panel"**. Light, flat style. Main window: PC list on the
left (name, status line such as "NINA running", online dot). The right panel shows the selected PC:
live screen thumbnail, action buttons (Full control, View only, Files, Terminal, Info, Power), every
disk with a free-space bar, and running transfers with progress. Mockups are kept in
`.superpowers/brainstorm/` (viewer-main-window.html, viewer-session-and-files.html).
**Themes (owner request 2026-12-04, "I often use it at night"):** every viewer window (main, session,
file manager, terminal) supports **Light**, **Dark** and **Night (red)**, switched from the title bar and
remembered. The default follows Windows' app light/dark setting. Night = black background, dim red text
and accents only (preserves dark adaptation at the telescope); the live screen picture is tinted red in
Night mode, and full-control sessions offer the same tint. All colours come from theme tokens (CSS
variables), never hard-coded per element. Mockup: `.superpowers/brainstorm/themes/viewer-themes.html`.
The CLI prints no colours, so it follows the console's own dark theme.
**GUI toolkit (my call):** Wails v2 (Go back end and HTML/CSS front end in WebView2, which ships with
Windows 10/11). The chosen look is a modern flat UI, easy in HTML and hard in classic Win32. The
remote screen is drawn on a canvas.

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
