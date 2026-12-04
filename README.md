# RigControl

RigControl lets you drive the PCs on your home network from one command line,
`rc`. Its main job today is moving files reliably: for example pulling last
night's astrophotography frames off the rig PC onto your main PC, resuming
automatically if the network drops, and checking every file with SHA-256.
It can also run commands on other PCs and show what each machine has done.

It is one program, `rc.exe`. Every PC runs a background node (the Windows service);
the `rc` commands talk to the node on the same PC, which talks to the other
PCs. PCs form a "household group" that trusts only its own members.

This is Plan 2 of 3 (core, CLI and Windows integration). See the end for what is still to come.

## Build

    set PATH=%PATH%;C:\Program Files\Go\bin
    go build -o rc.exe ./cmd/rc

Copy `rc.exe` to every PC (same folder everywhere is easiest, e.g. `C:\RigControl`).
The same code also builds for Linux (`GOOS=linux go build ./...`), for a NAS later.

Tests: `go test ./...` (`-short` skips the slow Linux cross-compile check).

## First-time setup

Install is one command. It copies `rc.exe` to `C:\Program Files\RigControl`,
adds it to the PATH, locks down the data folder, opens the firewall for the
local network and starts the Windows service. There are no manual steps.

1. Get `rc.exe` onto the PC (build it, see above, or copy it over).
2. Open an administrator console (Start, type `cmd`, right-click, Run as
   administrator) and run:

       rc service install

   Run it again any time to upgrade in place; keys and group membership are kept.
   The service starts with Windows, before anyone logs in.
3. On the main PC (the one you will mostly sit at), create the group:

       rc group create

4. Still on the main PC, get a one-time pairing code:

       rc group pair

   It prints an 8-character code shown as XXXX-XXXX, valid 10 minutes, 3 tries,
   and the exact `rc group join` command to run (one line per network address
   of this PC; use the one on the network both PCs share).
   Dashes and upper/lower case do not matter when you type the code.
5. On each other PC, join using the main PC's IP address and that code:

       rc group join 192.168.1.20 K7QX-2M4P

   The main PC learns the joining PC's address during the join (after checking
   its key there), so it can reach it even where discovery broadcasts are
   blocked, e.g. between Wi-Fi and Ethernet.
6. Check that everything is online (run on any PC):

       rc machines

After install, the account that ran `rc service install` can use `rc` from a
normal (non-admin) console, and so can elevated (administrator) consoles of
other admin accounts; a non-elevated console of another admin account cannot.
Other local accounts cannot either (`rc` answers `access_denied`). Only `rc service install` and `rc service uninstall` need an
administrator console.

If a PC does not show up (different subnet, or UDP blocked so automatic
discovery cannot see it), add it by address: `rc add 192.168.1.31`.

Give machines short names with `rc rename <machine> astrorig`; you can then
write `astrorig:D:\NINA` anywhere a remote path is expected. An alias is known
only on the PC where you set it; `rc cp` still works with it, because the PC
you type on resolves it before handing the copy to the destination.

A machine's name is its Windows computer name, lower-cased, with anything other
than letters, digits and `-` replaced by `-`. If two PCs end up with the same
name that way (e.g. `ASTRO_RIG` and `Astro-Rig`), set a different `"name"` in
`config.json` in the data folder of one of them before it joins.

If a PC is reinstalled (it gets a new key) and its join is refused because the
name is taken, run `rc forget <machine> --yes` on the main PC (and on any PC
that still lists the old one), then join again. `rc forget` only removes the
entry; if the old installation might still exist, `rc group revoke` it first.

### Windows Firewall

Nodes use TCP 47800 (the peer API) and UDP 47801 (discovery). `rc service
install` adds the inbound rules `RigControl TCP 47800` and `RigControl UDP
47801` (Private profile, local subnet only). You do not need to do anything.
If a rule is ever missing, `rc service status` shows it, and running
`rc service install` again fixes it. Last resort, from an administrator console:

    netsh advfirewall firewall add rule name="RigControl TCP 47800" dir=in action=allow protocol=TCP localport=47800 profile=private remoteip=localsubnet
    netsh advfirewall firewall add rule name="RigControl UDP 47801" dir=in action=allow protocol=UDP localport=47801 profile=private remoteip=localsubnet

### Defender / SmartScreen

Unsigned remote-control tools are often flagged by Windows Defender and
SmartScreen. That is expected for a program that runs commands and copies
files remotely. If `rc.exe` is blocked or quarantined, add a Defender
exclusion for the folder it lives in (Windows Security > Virus & threat
protection > Manage settings > Exclusions), and choose "Run anyway" on the
SmartScreen prompt.

## Everyday commands

Fetch last night's frames from the rig PC:

    rc ls astrorig:D:\NINA\2026-12-03 --glob "*.fits" --newer 18h
    rc pull astrorig:D:\NINA\2026-12-03 E:\Astro\2026-12-03

Run the same `pull` again and it copies only files that are new or changed
(same size and modification time are skipped; `--checksum` compares contents).
An interrupted pull continues where it stopped.

Useful options on `pull`/`push`/`cp`:

    --limit 50MB/s     cap the speed so the rig's network stays usable
    --glob "*.fits"    only matching names
    --newer 18h        only files changed within this long (also 2d)
    --parallel 4       files copied at once (default 4)
    --detach           start it and return immediately

A transfer is a job running on the destination PC. Ctrl+C or a dropped
connection never cancels it; it only stops you watching. Pick it up again with:

    rc wait <machine>/<id>

Copy the `job: ...` line that pull/push/cp/exec print when they start. The job
lives on the destination PC, so for a pull the machine name is this PC's own.

More commands:

    rc machines                      who is in the group and who is online
    rc disks [machine]               drives and free space
    rc ls / stat / mkdir / mv / rm   file operations (rm needs --yes, folders -r)
    rc push <local> <machine:dst>    copy this PC -> a machine
    rc cp <m1:src> <m2:dst>          copy between two machines directly
    rc exec astrorig -- cmd /c dir D:\NINA
    rc exec astrorig --timeout 10m -- powershell -File C:\scripts\backup.ps1
    rc jobs [machine]                running and recent jobs (kept 7 days)
    rc output <machine/id> --follow  what a job printed
    rc cancel <machine/id>           stop a running job
    rc log [machine]                 audit log: what was done on that PC
    rc forget <machine> --yes        drop a machine from this PC's list (reinstalled PC)

`rc exec` shows the output live and exits with the remote command's own exit
code. Ctrl+C leaves the command running on the remote PC.

## Screen and input

    rc screenshot astrorig                    save a PNG of the whole desktop
    rc screenshot astrorig -o rig.png         choose the file name
    rc screenshot astrorig --monitor 1        one monitor only
    rc click astrorig 640 360                 left click (--right, --middle, --double)
    rc click astrorig -1920 500               a monitor left of the main one
    rc move astrorig 640 360                  move the pointer
    rc scroll astrorig 640 360 -3             scroll down 3 notches (positive = up)
    rc type astrorig "hello"                  type text into the focused window
    rc key astrorig ctrl+s                    press a key or chord (enter, alt+f4, ...)

Coordinates are physical pixels of the whole virtual desktop, the same numbers
the screenshot uses. The screenshot prints its rectangle; a monitor left of or
above the main one has negative coordinates, and they work as they are, with
no `--` in front. For text that starts with a dash use `rc type astrorig -- -hello`.

`rc type` text is never logged, not on your PC, not on the rig, not in the
audit log. The logon screen is visible and usable too: `rc screenshot` shows
it, `rc type` the password and `rc key astrorig enter` log in. (Passwords you
type this way travel only over the group's encrypted connection.)

## Programs

    rc exec astrorig -- cmd /c dir D:\NINA        run a command, show its output
    rc exec astrorig --as system -- cmd /c whoami  run as SYSTEM
    rc start astrorig -- NINA.exe                  start a program with a window
    rc start astrorig --cwd D:\NINA -- NINA.exe
    rc ps astrorig --name nina                     list processes
    rc kill astrorig 4321 --yes                    kill one process
    rc kill astrorig --name notepad --yes          kill all matching a name

`rc exec` defaults to `--as user` (when installed as a service): the command
runs as the logged-in user, in that user's profile, with no visible window.
Do not use it for programs with a window; GUI programs belong to `rc start`,
which opens them on the rig's screen and returns the PID at once.
`--as system` is for when nobody is logged in (or you need SYSTEM rights).

`rc kill` needs `--yes`. It refuses system-critical processes and the rc node.
`rc info astrorig` shows the OS, load, memory, logged-in user and monitors.

## Power

    rc power astrorig reboot --yes
    rc power astrorig shutdown --yes
    rc power astrorig logoff --yes

`--yes` is required. The action runs 10 seconds after the request is accepted.
A PC that is shut down cannot be started again from here.

## Updating

Build the new `rc.exe`, then on the PC where you built it:

    rc update astrorig        one machine
    rc update --all           every online machine in the group, this PC last

The machine checks the file, swaps it in and restarts. If the new version does
not answer within 60 seconds it puts the old one back by itself. Each machine
ends with one of:

- `updated`: the new version is running.
- `up to date`: it already runs this exact build; nothing was done.
- `failed: ... rolled back`: the new version did not come up; the old one is
  running again. See `update.log` in the data folder of that machine.
- `failed: still updating ...`: the machine had not finished after the wait.
  Check `update.log` on that machine, then `rc machines`.

## The service

    rc service status                    installed? answering? firewall and PATH ok?
    rc service uninstall                 remove the service, PATH entry and firewall rules
    rc service uninstall --purge --yes   also delete the data folder (keys, membership)

Both need an administrator console (`status` works anywhere). Uninstall keeps
the data folder unless you add `--purge --yes`. It leaves the program folder
`C:\Program Files\RigControl` behind, because Windows cannot delete the
running `rc.exe`; it prints the `rmdir` command to remove it.
`rc service run` still runs the node in the foreground for testing; close it before `rc service install`.

### Scripts and Claude

Every command accepts `--json` and prints one JSON document (long operations
print JSON lines, one event per line). Scripts and Claude should always use
`--json` and check the exit code rather than parse the human text.

    rc machines --json
    rc pull astrorig:D:\NINA\2026-12-03 E:\Astro\2026-12-03 --json

In `rc exec --json` / `rc output --json` lines, command output is in `"data"`
when it is valid UTF-8 text, otherwise (e.g. `cmd` output in an OEM code page)
in `"data_b64"` as base64 of the exact bytes. Without `--json` the bytes are
written as they came.

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | Error (the message says what) |
| 2 | Usage error (bad arguments or missing flag) |
| 3 | Machine unreachable (or the connection to it was lost; job state unknown, check `rc jobs`) |
| 4 | Partial transfer failure (some files copied, some failed) |

`rc exec` and `rc wait` on an exec job exit with the remote command's own code,
so 3 or 4 can also come from the command itself; use `--json` to tell them apart.
On Linux a code outside 0..255 (e.g. a Windows crash code) becomes 1; Windows
keeps the full code.

## Security model

- Each PC has an Ed25519 identity key. No passwords exist anywhere.
- The group has its own certificate authority (CA). Only the main PC, and a
  backup you explicitly promote (`rc group promote`), hold the CA key and can
  add PCs. The CA key is never sent to a joining PC; `rc group promote` does
  copy it to the promoted PC, so only promote a PC you trust as much as the
  main one.
- All PC-to-PC traffic is HTTP/2 over mutual TLS 1.3; both sides must present a
  group-signed certificate.
- Joining uses a one-time 8-character code (CPace key exchange): valid 10
  minutes, 3 attempts, so it cannot be guessed or sniffed from the network.
- Only LAN addresses are accepted (private, link-local, loopback or your allowlist, `allow_cidrs` in `config.json` in the data folder).
- `rc group revoke <machine>` removes a PC for good; `rc group rekey` replaces
  the whole CA. Revoking a promoted PC is not final on its own: it keeps its
  copy of the CA key and could sign itself a new certificate. `rc group revoke`
  refuses such a PC unless you add `--rekey-ack`; then run `rc group rekey --yes`
  and re-pair every other PC. Everything done through the peer API is written to an audit
  log (`rc log`), rotated at 10 MB x 5 files.
- On a PC with the service installed, everything in `C:\ProgramData\RigControl`
  (keys, group data, logs) is readable only by SYSTEM and Administrators. Only
  `config.json` is readable by local users, so `rc` can find the pipe name and
  settings. Who may use the control pipe is set separately (`allowed_sids`):
  SYSTEM, Administrators and the account that ran `rc service install`.

## Known limitations right now

- No live viewer, no fast DXGI screen capture and no Ctrl+Alt+Del (Plan 3).
  Screenshots are single pictures.
- The folder lockdown assumes there is no hostile second Windows account on
  the PC (accepted risk): a local attacker who prepared the folder before
  install could still interfere. Do not use RigControl on a shared PC.
- Mapped network drives are listed by `rc disks` but cannot be transferred.
- The `-race` tests have not been run (the build PC has no cgo toolchain).
  Run `go test -race ./...` somewhere with gcc before relying on it heavily.
- Anything that needs real hardware (logon screen, UAC, RDP switching, two
  monitors, power, real service install and update) is covered only by
  `docs/manual-test-checklist.md`, not by automated tests.

## What comes next

Plan 3 (viewer): a desktop viewer app with live screen streaming (DXGI),
Ctrl+Alt+Del, and a file manager window.
