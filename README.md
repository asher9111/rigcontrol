# RigControl

RigControl lets you drive the PCs on your home network from one command line,
`rc`. Its main job today is moving files reliably: for example pulling last
night's astrophotography frames off the rig PC onto your main PC, resuming
automatically if the network drops, and checking every file with SHA-256.
It can also run commands on other PCs and show what each machine has done.

It is one program, `rc.exe`. Every PC runs a background node (`rc service run`);
the `rc` commands talk to the node on the same PC, which talks to the other
PCs. PCs form a "household group" that trusts only its own members.

This is Plan 1 of 3 (core and CLI). See the end for what is still to come.

## Build

    set PATH=%PATH%;C:\Program Files\Go\bin
    go build -o rc.exe ./cmd/rc

Copy `rc.exe` to every PC (same folder everywhere is easiest, e.g. `C:\RigControl`).
The same code also builds for Linux (`GOOS=linux go build ./...`), for a NAS later.

Tests: `go test ./...` (`-short` skips the slow Linux cross-compile check).

## First-time setup (this stage)

Do these once. You need an administrator console on each PC.

1. On every PC, start the node and leave the window open:

       rc service run

   For now it runs in the foreground. If you close the window, the PC drops
   out of the group until you start it again (Plan 2 makes it a Windows service).
   Stopping it (Ctrl+C or closing the window) also stops commands started with
   `rc exec` on this PC (they show as "interrupted" once the node is back);
   transfers resume when it starts again.
2. On the main PC (the one you will mostly sit at), create the group:

       rc group create

3. Still on the main PC, get a one-time pairing code:

       rc group pair

   It prints an 8-character code shown as XXXX-XXXX, valid 10 minutes, 3 tries,
   and the exact `rc group join` command to run (one line per network address
   of this PC; use the one on the network both PCs share).
   Dashes and upper/lower case do not matter when you type the code.
4. On each other PC, join using the main PC's IP address and that code:

       rc group join 192.168.1.20 K7QX-2M4P

   The main PC learns the joining PC's address during the join (after checking
   its key there), so it can reach it even where discovery broadcasts are
   blocked, e.g. between Wi-Fi and Ethernet.

5. Check that everything is online (run on any PC):

       rc machines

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

Nodes use TCP 47800 (the peer API) and UDP 47801 (discovery). `rc service run`
adds the inbound rules `RigControl TCP 47800` and `RigControl UDP 47801`
(Private profile, local subnet only) automatically when it is run as
administrator. Rules that already exist are left alone, and without
administrator rights it prints a warning and keeps running. Skip this with
`rc service run --no-firewall`.

Manual fallback (from an administrator console):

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

## Known limitations right now

- Key files in `C:\ProgramData\RigControl` (identity and CA keys) are not yet
  locked down with Windows ACLs; Plan 2 does that. Acceptable while you are the
  only user of these PCs; do not use it on a shared PC.
- The node runs in a console window, not as a service.
- `exec` runs as the account that started the node. There is no
  "run as the logged-in user's desktop session" routing yet (Plan 2); `--as`
  is accepted but not yet meaningful.
- No screenshots or mouse/keyboard control yet (Plan 2), and no live viewer (Plan 3).
- Mapped network drives are listed by `rc disks` but cannot be transferred.
- The `-race` tests have not been run (the build PC has no cgo toolchain).
  Run `go test -race ./...` somewhere with gcc before relying on it heavily.

## What comes next

Plan 2 (Windows integration):
- Install, uninstall and status for the Windows service (firewall rules included)
- Data-directory ACLs; a session agent so `exec --as user` runs in your desktop session
- `start`, `ps`, `kill`, `info`, `power`, `update`
- `screenshot`, `click`, `move`, `scroll`, `type`, `key`

Plan 3 (viewer):
- A desktop viewer app with live screen streaming and a file manager window
