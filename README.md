# RigControl

RigControl lets you drive the PCs on your home network from one command line,
`rc`. Its main job today is moving files reliably: for example pulling last
night's astrophotography frames off the rig PC onto your main PC, resuming
automatically if the network drops, and checking every file with SHA-256.
It can also run commands on other PCs and show what each machine has done.

It is one program, `rc.exe`. Every PC runs a background node (the Windows service);
the `rc` commands talk to the node on the same PC, which talks to the other
PCs. PCs form a "household group" that trusts only its own members.

This is Plan 3 of 4 (core, CLI, Windows integration and the viewer). See the end for what is still to come.

## Build

    set PATH=%PATH%;C:\Program Files\Go\bin
    powershell -File build.ps1

This builds `rc.exe`, `rc-viewer.exe` (the viewer) and
`RigControl-Setup-<version>.exe` (both of them in one installer) in the
project folder. `powershell -File build.ps1 -Version 0.3.0` sets the version
text. If you only need the command line, `go build -o rc.exe ./cmd/rc` is enough.

The setup is the one file to copy to your PCs (see "First-time setup").
The same code also builds for Linux (`GOOS=linux go build ./...`), for a NAS later.

The icon and the Windows resources (icon, manifest, version information) are
committed (`assets\rigcontrol.ico`, `cmd\*\rsrc_windows_amd64.syso`), so the
build needs no C compiler. After changing the design run `go run ./tools/mkicon`,
then `powershell -File tools\resources.ps1` (needs MinGW's `windres` on the PATH).

Tests: `go test ./...` (`-short` skips the slow Linux cross-compile check).

## First-time setup

Install is one double-click. RigControl Setup copies `rc.exe` and the viewer to
`C:\Program Files\RigControl`, adds it to the PATH, locks down the data
folder, opens the firewall for the local network, adds the Start-menu
shortcut "RigControl Viewer" and starts the Windows service. There are no
manual steps.

1. Copy `RigControl-Setup-x.y.z.exe` to the PC (USB stick, network share)
   and double-click it. Windows asks for administrator rights once (say Yes).
   The first time on each PC, SmartScreen may say "Windows protected your
   PC", because the setup is not signed: click "More info", then "Run anyway".
2. A console window lists each step as it happens and ends with "Press Enter to close".
   The service starts with Windows, before anyone logs in. RigControl now
   also appears in Windows Settings > Apps > Installed apps.

   To update, run the newer setup the same way; keys and group membership
   are kept. To uninstall, see "The service" below.

   Without the setup: put `rc.exe` (and `rc-viewer.exe`) in one folder and
   run `install.bat` from that folder (it asks for administrator rights), or
   run `rc service install` in an administrator console. Both do the same
   install, but RigControl is then not listed in Installed apps.
3. When the setup is done it opens RigControl Viewer for you (it says
   "RigControl Viewer is open."); if that fails, open it from the Start menu.
   Do the same on every PC. Then see "Adding a PC".

## Adding a PC

Do this once for each PC after the first, with the mouse only. Both PCs need
RigControl installed (above) and must be on the same network.

1. On the new PC, open RigControl Viewer. Under the PC list it shows
   **RigControl PCs on your network**, each with its address and the start of
   its key. Click **Join** next to your main PC. (This list only has Join
   buttons on a PC that is in no group. A PC that is already in a group just
   tells you "New PC found: <name> - open the viewer on <name> and click
   Join".) A PC that is in another group is listed as "group of <its main
   PC>"; the Join button asks exactly the PC you clicked.
2. The new PC shows "Asking <main PC> to let this PC in. Check that <main PC>
   shows the code **482 913** - click Allow there."
3. On the main PC a window pops up: "**<new PC>** (192.168.1.23) wants to join
   your PCs. Code **482 913**." Check that the two codes are the same, then
   click **Allow** (or **Deny**). If the main PC's viewer is closed, the
   request waits for up to 10 minutes and pops up as soon as the viewer is
   opened; if its window is minimised, its taskbar button flashes. If the
   codes differ, click Deny.
4. The main PC's window now keeps the name, address and code and says
   "Waiting for <new PC> to confirm..." (with a Cancel button). The new PC
   asks "Did you click Allow on <main PC> for code 482 913?" Click **Yes,
   join** (or **No** to cancel). Then the new PC says "Done - this PC is now
   in your group." and both PCs list each other within seconds; the main PC
   shows "<new PC> joined" for 5 seconds. If you click No, nothing changes on
   either PC. Deny, a No, or no answer within 10 minutes is also reported on
   both PCs ("<new PC> said no", "<new PC> cancelled", "Request expired").
   If something on your network keeps starting join requests and dropping
   them, the main PC pauses join requests for 10 minutes and says so.

The very first PC needs no set-up step: it becomes the group's main PC
automatically when it first allows a PC in. Only the main PC (the one that
holds the group's key) can allow; on another PC of the group the popup says
which PC to use.

The same from a console (for scripts, or PCs with no screen):

- New PC: `rc group join <main PC's name>`; it prints a six-digit code and
  waits. On the main PC, `rc group requests` lists who is asking with the same
  code; run `rc group allow <name>`, which asks you to confirm that code (or
  pass `--code 482913`), or `rc group deny <name>`. The new PC then asks
  whether to join; answer y (or give `rc group join` `--yes`).
- With a one-time code instead (no need to be on the same network segment for
  discovery): on the main PC run `rc group create` once, then `rc group pair`,
  which prints an 8-character code XXXX-XXXX (valid 10 minutes, 3 tries) and
  the exact `rc group join` command to run. On the other PC:

      rc group join 192.168.1.20 K7QX-2M4P

  Dashes and upper/lower case do not matter when you type the code. The main
  PC learns the joining PC's address during the join (after checking its key
  there), so it can reach it even where discovery broadcasts are blocked, e.g.
  between Wi-Fi and Ethernet.

Check that everything is online (run on any PC):

    rc machines

After install, the account that ran the setup (or `rc service install`) can use `rc` from a
normal (non-admin) console, and so can elevated (administrator) consoles of
other admin accounts; a non-elevated console of another admin account cannot.
(The allowed account is the one that approves the administrator prompt.)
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
47801` (every network type, local subnet only: it works whether Windows calls
your network Private or Public; nobody gets in without being paired). You do
not need to do anything. If the viewer finds no other PC, it says what to check.
If a rule is ever missing, `rc service status` shows it, and running
`rc service install` again fixes it. Last resort, from an administrator console:

    netsh advfirewall firewall add rule name="RigControl TCP 47800" dir=in action=allow protocol=TCP localport=47800 profile=any remoteip=localsubnet
    netsh advfirewall firewall add rule name="RigControl UDP 47801" dir=in action=allow protocol=UDP localport=47801 profile=any remoteip=localsubnet

### Defender / SmartScreen

Unsigned remote-control tools are often flagged by Windows Defender and
SmartScreen. That is expected for a program that runs commands and copies
files remotely. On the first run of a new setup SmartScreen shows "Windows
protected your PC": click "More info", then "Run anyway". If `rc.exe` is
blocked or quarantined, add a Defender exclusion for
`C:\Program Files\RigControl` (Windows Security > Virus & threat
protection > Manage settings > Exclusions) and run the setup again.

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

## The viewer

`rc-viewer.exe` is a window app for the same PCs: a PC list, a live screen
you can control, and a two-pane file manager. It uses the same group and the
same trust as `rc`. Nothing new to set up.

### Get it

RigControl Setup installs it to `C:\Program Files\RigControl` and adds a
Start-menu shortcut called "RigControl Viewer" (`rc service install` does
the same if `rc-viewer.exe` sits next to `rc.exe`). Run the setup again after
every new build (see "Updating" below). Open it from the Start menu.

Only the account that ran the setup (or `rc service install`) can use the viewer, and so can
elevated (administrator) consoles of other admin accounts. This is the same rule as for `rc`.
The account that approves the administrator prompt is the one that becomes the
allowed user: if a standard account types an admin's password there, the admin is allowed, not the standard account.
It needs the WebView2 runtime, which ships with Windows 10 and 11. If it is
missing, the viewer shows a message: "RigControl Viewer needs the Microsoft
Edge WebView2 Runtime — get it from microsoft.com/edge/webview2".

### Main window

- A list of your PCs with an online dot. Click one to see its picture
  (a small screenshot that refreshes by itself), its disks with free space,
  and its running and recent transfers with a progress bar.
- Buttons: **Full control**, **View only**, **Files**, **Info** and **Power**
  (Reboot, Shut down, Log off; each asks you to confirm and runs after 10
  seconds, like `rc power`).
- The System / Light / Dark control at the top right picks the theme. System
  follows Windows, and is the first-start choice. Your choice is remembered.
- **RigControl PCs on your network** (under the PC list, only when there are
  some): PCs that are not in your group, each with a **Join** button; see
  "Adding a PC". A popup asks you to Allow or Deny when another PC asks to join.
- The picture and the lists stop refreshing while the window is minimised.

### Live session window

Full control and View only both open a session window.

- **Control** sends your mouse and keyboard to the PC. **View only** sends
  nothing at all.
- **Ctrl+Alt+Del** opens the Windows security screen on the PC. **Win** and
  **Alt+Tab** press those keys on the PC. Your own PC would otherwise keep them.
- **Clipboard** (on by default): your clipboard goes to the PC when you click
  into the window, and the PC's clipboard comes to you when you click out.
  Text only. Turn it off with the same button.
- The monitor box picks which monitor you see. One at a time.
- **Quality** is Fast, Balanced or Sharp. **FPS** is 5, 10, 20 or 30. The default
  is Balanced at 10. Lower them on slow Wi-Fi.
- **Fit** scales the screen to the window. **1:1** shows real pixels; scroll
  to move around. **Full screen** fills the viewer window.
- The bar at the bottom shows frames per second, data rate, the PC's screen
  size and how long ago the PC last sent anything.
- If the connection drops or the PC changes its screen resolution, the
  viewer reconnects by itself.
- Minimise the window and the stream stops, so the rig is left alone. Restore
  it and the picture comes back.
- If you close the window or lose the connection while a key is held down,
  the PC releases it. No stuck Shift or Ctrl.
- The Pause key sends a real Pause. NumLock is sent as NumLock.

The live connection is built so the picture never falls more than about a
second behind, even on slow Wi-Fi. If the network cannot keep up, old frames
are thrown away and you see the newest one. The picture may get choppy, but
it does not run late, and your clicks stay quick.

On the logon screen, the lock screen and UAC prompts the fast capture
cannot see the screen. The agent switches to a slower capture by itself and
switches back when you are logged in. You will see a lower frame rate there
and nothing else changes. You can type the password and press Enter.

### Files

The **Files** button opens a two-pane file manager. Each pane has a PC list,
a path box, drive buttons and a file table.

- Pick a PC and a folder on each side. Select files and press **Copy →**
  or **← Copy**, or drag them to the other pane.
  A folder is copied *into* the other folder, as in Explorer (D:\NINA into
  E:\Astro gives E:\Astro\NINA). This differs from a bare `rc cp folder dst`.
  If the folder already exists there, the viewer asks before merging.
- Transfers appear at the bottom with a progress bar and a **Cancel** button.
  They are normal RigControl jobs: checked with SHA-256, resumed after a
  network drop. `rc jobs` shows them too.
- **New folder**, **Rename** (F2) and **Delete** (Delete key). Delete asks first.
  For a folder it also says how many files go with it ("Everything inside
  is deleted too: N files.").

### Ctrl+Alt+Del from the command line

    rc key astrorig ctrl+alt+del

This asks the PC's service to send Ctrl+Alt+Del. It works at the logon screen too.

### What install changes for this

Windows only lets a service send Ctrl+Alt+Del if the policy
`SoftwareSASGeneration` allows it. `rc service install` sets it (services
allowed) and remembers the old value. `rc service uninstall` puts the old value back.
`rc service status` shows whether it is in place. To look at it yourself:

    reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System" /v SoftwareSASGeneration

Uninstall also removes the viewer's Start-menu shortcut.

### Viewer limits

- No terminal window yet. That is Plan 4.
- No H.264. The picture is sent as small JPEG or PNG tiles (Fast and Balanced use JPEG,
  Sharp uses PNG), and only the parts that
  changed. A busy screen on slow Wi-Fi will be choppy.
- One monitor at a time in a live session.
- Full screen fills the viewer window only, not yet the whole display
  (it does not cover the taskbar).
- The window size is not remembered when you close it.
- On the rig (an Intel N100), the goal is that the agent uses 10 % CPU or
  less at 10 fps Balanced while NINA and PHD2 run. This is a target to check
  with `docs/manual-test-checklist.md`, not something already measured.

## Updating

The simple way: run the newer `RigControl-Setup-x.y.z.exe` on each PC (close
the viewer there first). It updates `rc.exe` and the viewer, and keeps the
keys and group membership. A setup older than the installed version refuses
to run (so an old setup, or the `rc-setup.exe` kept in the program folder after
an `rc update`, cannot downgrade by accident); add `--force` to install it
anyway. Builds with the version `dev` are never refused. After `rc update`
the version in Installed apps follows when the service restarts.

From the command line, without visiting the PCs: build, then on the PC where
you built it (it sends this `rc.exe` and the `rc-viewer.exe` next to it):

    rc update astrorig        one machine
    rc update --all           every online machine in the group, this PC last

The machine checks the file, swaps it in and restarts. If the new version does
not answer within 60 seconds it puts the old one back by itself. Each machine
ends with one of:

- `updated`: the new version is running. When a viewer was sent too, the
  line adds `viewer updated`, `viewer up to date` or `viewer failed: ...`.
  A viewer window open on that PC keeps the old viewer until it is closed and
  opened again (`viewer updated (open viewer windows use it once reopened)`).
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

The easy way to uninstall: Windows Settings > Apps > Installed apps >
RigControl > Uninstall. It removes the service, the PATH entry, the firewall
rules, the Start-menu shortcut and the program folder, and keeps the data
folder `C:\ProgramData\RigControl` (this PC's keys and group membership), so
installing again later puts the PC straight back in the group. If the viewer
is still open, its file stays behind with a note to close it and delete the
folder. To remove everything, including the keys, run
`rc service uninstall --purge --yes` in an administrator console instead.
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
  SYSTEM, Administrators and the account that ran the setup (or
  `rc service install`), i.e. the account that approved the administrator prompt.
- RigControl Setup runs elevated, so nothing it runs may be swapped by another
  program. It unpacks into a new folder inside `C:\Program Files\RigControl.tmp`
  (not `%TEMP%`) and keeps that folder and every program in it open, so that
  they cannot be renamed, deleted or changed, until the program it starts from
  there is running. Folder permissions are a second layer: RigControl.tmp is
  made so that only SYSTEM and Administrators can change it. The setup, `rc
  service install` and `rc service status` (the `program files:` line) also
  check that `C:\Program Files` itself is protected (owned by TrustedInstaller,
  SYSTEM or Administrators, and nobody else may delete, rename or add entries
  in it). If it is not, they warn and carry on: programs running as that
  account could change RigControl's files there too. To restore the standard
  owner, in an administrator console:
  `icacls "C:\Program Files" /setowner "NT SERVICE\TrustedInstaller"`.

## Known limitations right now

- No terminal window in the viewer yet (Plan 4); see "Viewer limits" above
  for the rest of what the viewer cannot do.
- The folder lockdown assumes there is no hostile second Windows account on
  the PC (accepted risk): a local attacker who prepared the folder before
  install could still interfere. Do not use RigControl on a shared PC.
- Mapped network drives are listed by `rc disks` but cannot be transferred.
- The race detector needs a C compiler (WinLibs GCC on the build PC):
  `$env:CGO_ENABLED=1; go test -race ./...` — last run clean on 2026-12-05.
- Anything that needs real hardware (logon screen, UAC, RDP switching, two
  monitors, power, real service install and update) is covered only by
  `docs/manual-test-checklist.md`, not by automated tests.

## What comes next

Plan 4: a terminal window in the viewer. See `docs/superpowers/plans/` for
deferred items from each plan.

## License

MIT. See [LICENSE](LICENSE).
