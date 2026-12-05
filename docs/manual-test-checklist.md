# RigControl manual test checklist (Plans 2 and 3, and RigControl Setup)

Automated tests cannot cover real hardware. Run this on the rig ("astrorig")
and the main PC before relying on a new build. Commands are run on the main PC
unless said otherwise. `[2 PCs]` marks items that need a second PC. Tick each
item when the expected result happens.

## 1. Install

1. [ ] Fresh PC, administrator console: `rc service install`.
   Expect: steps listed, no errors; `rc service status` says installed and
   answering; `rc` works from a new console on any folder (it is on the PATH).
2. [ ] Firewall: `netsh advfirewall firewall show rule name=all | findstr RigControl`.
   Expect: `RigControl TCP 47800` and `RigControl UDP 47801`, profiles
   Domain,Private,Public, remote IP LocalSubnet. A PC updated from 0.3.3 or
   older (Private only) shows the same after the service restarts.
3. [ ] Join the group: main PC `rc group create`, `rc group pair`; rig
   `rc group join <main-ip> <code>`; then `rc machines`. `[2 PCs]`
   Expect: both machines online.
4. [ ] Run `rc service install` a second time (upgrade), then `rc group status`
   and `rc machines`.
   Expect: install succeeds, membership kept, rig still online.
5. [ ] On a PC where `rc service run` is open in a console, run
   `rc service install` in an admin console.
   Expect: refused with "close the `rc service run` window first"; nothing changed.
6. [ ] Non-elevated console of the same account that ran the install:
   `rc service status` and `rc machines`.
   Expect: both work without "access denied".

## 2. After reboot

7. [ ] Reboot the rig and do NOT log in. From the main PC wait about a minute,
   then `rc machines`. `[2 PCs]`
   Expect: astrorig is online before anyone has logged in.
8. [ ] Still logged out: `rc screenshot astrorig -o logon.png`.
   Expect: the picture shows the Windows logon screen.
9. [ ] `rc type astrorig "<password>"` then `rc key astrorig enter`.
   Expect: the rig logs in; the desktop appears in a new `rc screenshot astrorig`.
   Check `rc log astrorig`: the password text appears nowhere.
10. [ ] `rc exec astrorig --as system -- cmd /c whoami` while nobody is logged in.
    Expect: `nt authority\system`.

## 3. Screen and input

11. [ ] `rc screenshot astrorig`. Expect: PNG saved, rectangle printed, picture
    shows all monitors.
12. [ ] Click accuracy on a high-DPI, two-monitor rig: take a screenshot, pick
    a button on each monitor, `rc click astrorig X Y` using the picture
    positions (physical pixels). Expect: the right button is hit on both monitors.
13. [ ] Monitor left of the primary: `rc click astrorig -1920 500` (adjust to
    your layout, no `--`). Expect: the click lands at that spot on the left monitor.
14. [ ] `rc move astrorig 640 360`, `rc scroll astrorig 640 360 -3` over a
    scrollable window. Expect: pointer moves, window scrolls down.
15. [ ] Open Notepad on the rig, `rc type astrorig "hello"`, `rc key astrorig ctrl+a`.
    Expect: text typed, then selected.
16. [ ] Trigger a UAC prompt on the rig (e.g. `rc start astrorig -- regedit`),
    then `rc screenshot astrorig`. Expect: the prompt is visible; `rc key astrorig left`
    then `rc key astrorig enter` (or `rc click` on Yes) answers it.
17. [ ] Switch the rig between the console and an RDP session (log in over
    RDP, then back at the console), `rc screenshot astrorig` after each,
    waiting a few seconds. Expect: screenshots follow the active session
    within a few seconds.
18. [ ] During that user switch run `rc type astrorig "zzz"` repeatedly while
    switching. Expect: the text never appears in the old (now background) session.
19. [ ] `rc info astrorig`. Expect: OS, load, memory, logged-in user, monitors.

## 4. Programs

20. [ ] `rc exec astrorig -- cmd /c whoami`. Expect: the logged-in user, not SYSTEM.
21. [ ] `rc exec astrorig -- cmd /c echo %USERPROFILE%`. Expect: the logged-in
    user's profile folder (`C:\Users\<name>`).
22. [ ] `rc exec astrorig -- cmd /c ping -n 60 127.0.0.1`, press Ctrl+C, then
    `rc jobs astrorig` and `rc cancel astrorig/<id>`, then `rc ps astrorig --name ping`.
    Expect: after the cancel, no `ping.exe` is left running (tree kill).
23. [ ] `rc start astrorig -- notepad`. Expect: PID printed at once; Notepad
    appears on the rig's screen (`rc screenshot astrorig`).
24. [ ] `rc start astrorig -- NINA.exe` (use NINA's full path if needed).
    Expect: NINA opens on the rig's screen.
25. [ ] `rc exec` in the logged-out state with default `--as user`.
    Expect: a clear message that nobody is logged in (hint to use `--as system`).
26. [ ] `rc ps astrorig --name notepad`, then `rc kill astrorig <pid> --yes`.
    Expect: Notepad closes. Without `--yes` the kill is refused (exit 2).

## 5. Power

27. [ ] `rc power astrorig reboot` (no `--yes`). Expect: refused, nothing happens.
28. [ ] `rc power astrorig reboot --yes`. Expect: accepted; the rig restarts
    after about 10 seconds and comes back online without anyone logging in.
29. [ ] `rc power astrorig logoff --yes`. Expect: the user is logged off,
    the service stays reachable.

## 6. Update

30. [ ] Build a newer `rc.exe` on the main PC; `rc update astrorig`. `[2 PCs]`
    Expect: `updated`; `rc machines` shows the new version; the service
    restarted and the group works.
31. [ ] `rc update astrorig` again with the same build. Expect: `up to date`.
32. [ ] `rc update --all`. Expect: each machine reports its result, this PC last.
33. [ ] Update to a deliberately broken build (a copy of rc.exe that exits
    immediately, e.g. built with a `main` that returns). Expect:
    `failed: ... rolled back`; the old version still answers (`rc machines`);
    `update.log` in `C:\ProgramData\RigControl` on the rig explains it.
34. [ ] Reboot the rig during the 60 second window of an update. Expect: no
    automatic rollback in that case. Afterwards check `rc service status` and
    `update.log`; if the service is not running the new version, run
    `rc service install` on the rig again.

## 7. Security

35. [ ] With a second local (non-admin) Windows account on the rig, try to
    read `type C:\ProgramData\RigControl\ca.key` and `identity.key`.
    Expect: access denied. `config.json` is readable.
36. [ ] As that second non-admin account, `rc machines`. Expect: it FAILS (the
    control pipe is limited to the installing account and elevated
    Administrators). The error code is `access_denied`, exit 1, with a message
    that this Windows account isn't allowed to use RigControl on this PC. An
    elevated admin console still works.
37. [ ] `rc service uninstall` in an admin console, then `rc service status`.
    Expect: service, PATH entry and firewall rules gone; data folder kept;
    the message tells how to remove `C:\Program Files\RigControl`.
38. [ ] `rc service uninstall --purge` without `--yes`. Expect: refused. With
    `--purge --yes`: data folder deleted.
39. [ ] Optional, elevated PowerShell on a dev PC (installs a temporary
    `RigControlTest` service and removes it):

        $env:RC_ADMIN_TESTS=1; go test ./internal/winsvc -run TestAdmin -count=1

    Expect: `ok`; no `RigControlTest` service remains (`sc query RigControlTest`).

## 8. Viewer

Run these with `rc-viewer.exe` installed by `rc service install` on the main
PC. "The rig" is astrorig. Task Manager is on the rig unless said otherwise.

40. [ ] Start menu, "RigControl Viewer". Expect: the main window opens in the
    Windows theme (light or dark as Windows is set).
41. [ ] Click Light, then Dark, then System (System follows the Windows theme), close the viewer and open it again. Expect: the
    last choice is still set.
42. [ ] Select AstroRig in the list. Expect: its picture appears and refreshes
    by itself; disks show free space. Minimise the viewer and watch the
    network graph in Task Manager on the rig. Expect: it goes flat; restore
    the window and the picture refreshes again.
43. [ ] Rig busy with NINA and PHD2 running: "Full control" on AstroRig at
    10 fps, Balanced, for 30 minutes. Expect: the `rc.exe` agent uses 10 %
    CPU or less (Task Manager, Details), and the rig does not throttle.
44. [ ] Same over Wi-Fi. Expect: the picture may be choppy but never more than
    about a second behind, and mouse and keys stay responsive. Drag a NINA
    panel to move it.
45. [ ] Minimise the session window. Expect: within a few seconds the rig's
    network and `rc.exe` CPU drop to idle. Restore it: the picture returns.
46. [ ] In Control mode hold Shift and close the viewer window. Expect: nothing
    is left held on the rig (type in Notepad on the rig: normal letters).
47. [ ] Hold Shift in a live session and restart the RigControl service on the
    rig (`sc stop RigControl` then `sc start RigControl` there, as admin).
    Expect: no stuck Shift afterwards.
48. [ ] Hold Shift in a live session, switch the rig's Wi-Fi off for 10 s, back
    on. Expect: nothing stays pressed on the rig.
49. [ ] Reboot the rig, do not log in, open Full control. Expect: the logon
    screen is shown live (slower is fine). Leave the logon screen still for
    30 s. Expect: the session status bar shows about 0 kbit/s (keepalives
    only). Type the password, press Enter. Expect: the desktop appears and
    the picture keeps updating.
50. [ ] Start a UAC prompt on the rig (`rc start astrorig -- regedit`). Expect:
    the prompt is visible in the session and you can click Yes.
51. [ ] Click the "Ctrl+Alt+Del" button. Expect: the security screen opens on
    the rig. Also `rc key astrorig ctrl+alt+del`: same result.
52. [ ] Copy text on the main PC, click into the session window, paste in
    Notepad on the rig. Then copy text on the rig, click out of the window,
    paste on the main PC. Expect: the text arrives both ways.
53. [ ] Rig with a 4K monitor at 150 % scaling placed left of the primary:
    pick that monitor and click a 1-pixel target (for example a window
    border or a checkbox edge). Expect: the click lands on it, in Fit and
    1:1 modes.
54. [ ] Change the rig's display resolution during a session. Expect: the
    viewer reconnects by itself and shows the new size correctly.
55. [ ] Press Pause, and NumLock, in the session with a key tester app on the
    rig (or Notepad and watch the NumLock LED). Expect: Pause arrives as
    Pause and NumLock as NumLock.
56. [ ] Switch to "View only" and move the mouse, click and type. Expect:
    nothing happens on the rig.
57. [ ] Keep the main window and one session window open at once, use both
    for a few minutes. Expect: both keep updating and working.
58. [ ] Files: AstroRig `D:\` on the left, this PC on the right. Select a large
    folder of frames and Copy. Expect: progress bar moves; Cancel stops it;
    the files that finished are intact (SHA-256 checked). Delete a test file:
    it asks first, then it is gone.
59. [ ] After `rc service uninstall`, run
    `reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System" /v SoftwareSASGeneration`.
    Expect: the value is back to what it was before install (or missing, if
    it was missing). The Start-menu shortcut is gone.

## 9. RigControl Setup

Build with `powershell -File build.ps1 -Version x.y.z`; use
`RigControl-Setup-x.y.z.exe` from the project folder.

60. [ ] Copy the setup to a PC that never had RigControl and double-click it.
    Expect: SmartScreen "Windows protected your PC" on the first run (unsigned):
    "More info", then "Run anyway"; then one administrator prompt; a console
    shows "RigControl Setup x.y.z", the install steps (including "copied
    rc-setup.exe" and "added RigControl to Windows Installed apps") and
    "Press Enter to close". `rc service status` in a new console: everything
    `ok`, including `installed apps`.
61. [ ] Icon: the setup file in Explorer, "RigControl Viewer" in the Start
    menu, the viewer's window in the taskbar (Alt+Tab too) and RigControl in
    Settings > Apps > Installed apps all show the blue monitor icon.
    Installed apps lists RigControl, version x.y.z, publisher RigControl.
62. [ ] Update: build a newer version, run its setup on the same PC (viewer
    closed). Expect: steps say the service was stopped and updated;
    `rc machines` shows the new version; group membership kept; Installed
    apps shows the new version.
63. [ ] Run the setup with the viewer open. Expect: the install finishes
    without an error and the service runs the new version; after the viewer
    is reopened it is the new one too. (If a warning asks to close the viewer
    instead, close it and run the setup again.)
64. [ ] Settings > Apps > Installed apps > RigControl > Uninstall. Expect: an
    administrator prompt, a console listing the steps, "Your group membership
    and keys in C:\ProgramData\RigControl were kept", "Press Enter to close".
    Afterwards `C:\Program Files\RigControl` is gone, `C:\ProgramData\RigControl`
    is still there, RigControl is no longer in Installed apps, the Start-menu
    shortcut is gone and `sc query RigControl` says the service does not exist.
65. [ ] Uninstall with the viewer open. Expect: uninstall finishes with "close
    RigControl Viewer, then delete C:\Program Files\RigControl"; after closing
    the viewer that folder can be deleted.
66. [ ] Install again with the setup after 64. Expect: the PC is back in the
    group without `rc group join` (`rc machines` from another PC). `[2 PCs]`

## 10. Easy pairing (click flow)

Two PCs with RigControl installed, neither in a group (or the new one in none).

67. [ ] Join: on the new PC's viewer (in no group), "RigControl PCs on your
    network" lists the other PC with its address, key start and a Join button
    within ~10 s. Click Join. Expect: a dialog "Asking <host> to let this PC
    in. Check that <host> shows the code ..."; on the host a popup "<new PC>
    (<ip>) wants to join your PCs. Code ...", with the same code. Allow.
    Expect: the host's popup keeps the name, address and code, says "Waiting
    for <new PC> to confirm..." and has a Cancel button; the new PC asks "Did
    you click Allow on <host> for code ...?" Click Yes, join. Expect: no
    Cancel button any more, "Joining...", then "Done - this PC is now in your
    group."; the host's popup says "<new PC> joined" in green and closes after
    5 s; both viewers list each other within seconds; the "on your network"
    section is gone on the new PC. `[2 PCs]`
67a. [ ] No: repeat 67 but click No on the new PC. Expect: "Cancelled. This PC
    was not added."; the host says "<new PC> said no"; nothing changes on
    either PC (neither lists the other, and a PC that had no group still has
    none). `[2 PCs]`
67b. [ ] Host Cancel: repeat 67, but click Cancel in the host's waiting popup.
    Expect: the new PC reports the request was declined; nothing changes.
    `[2 PCs]`
67c. [ ] A PC that is in a group shows no Join buttons: with the host in its
    group and a third fresh PC on the network, the host's viewer says "New PC
    found: <name> - open the viewer on <name> and click Join". `[3 PCs]`
67d. [ ] Minimised host: minimise the host's viewer, click Join on the new PC.
    Expect: within ~10 s the host's taskbar button flashes; restoring the
    window shows the popup. `[2 PCs]`
67e. [ ] Dropped requests: on the joining PC start `rc group join <host>`
    and press Ctrl+C right away, three times within a few minutes. Expect: the
    host's viewer shows "Join requests are paused until HH:MM - something on
    your network kept starting join requests and dropping them." (a wrong code
    in `rc group allow` is only refused, it does not pause). `[2 PCs]`
67f. [ ] Nothing found: on a PC in no group, with no other RigControl PC on
    the network (or the other one switched off), open the viewer. Expect:
    "Looking for your other RigControl PCs..." for about 10 s, then "No other
    RigControl PCs found yet - still looking." with what to check, including
    this PC's address and version. Switch the other PC on: it appears with a
    Join button within about 30 s. With the Wi-Fi off: "This PC isn't
    connected to a network." Delete the rule `RigControl UDP 47801` and wait
    a minute: the list starts with "Windows Firewall isn't open for
    RigControl on this PC" (run the setup again to put it back). `[2 PCs]`
67g. [ ] Public network: set this PC's network to Public in Windows Settings.
    Expect: the PCs still see each other and connect. `[2 PCs]`
68. [ ] Deny: repeat 67 on a fresh PC and click Deny. Expect: "<host> said
    no." on the joiner, no group change. `[2 PCs]`
69. [ ] Expiry: send a request and answer nothing for 10 minutes. Expect: the
    joiner says "No answer from <host> within 10 minutes." and the host's
    popup disappears by itself. `[2 PCs]`
70. [ ] Cancel: click Join, then Cancel. Expect: the popup on the host
    disappears within a few seconds. `[2 PCs]`
71. [ ] Closed viewer: close the host's viewer, click Join on the new PC,
    wait a minute, open the host's viewer. Expect: the popup appears at once
    with the same code. `[2 PCs]`
72. [ ] Two requests at once (two new PCs): the popups appear one at a time;
    answering one shows the next. `[3 PCs]`
73. [ ] Allow's check on a PC that is in a group but is not its main PC (no
    CA key): the new PC clicks Join next to that member. Expect: an error on
    the new PC ("Ask on <main PC>", naming the main PC); no popup on the
    member. `[3 PCs]`
74. [ ] Setup opens the viewer without admin rights: run the setup on a PC.
    Expect: "RigControl Viewer is open."; in Task Manager > Details (add the
    Elevated column) rc-viewer.exe says Elevated: No while the setup console
    is still open. (With UAC turned off Explorer itself is elevated; the
    viewer is then too, which is expected.) If the administrator prompt was
    answered with another account's password, the setup prints the Start-menu
    hint instead of opening the viewer.
75. [ ] Click inside the setup console window, on the text and on empty
    space, while it installs. Expect: the setup does not freeze; the steps
    keep appearing, and Enter at the end closes it.
76. [ ] Watch the setup install. Expect: the lines ("copied rc.exe ...",
    "locked the data folder ...", "created the RigControl service ...")
    appear one by one while it works, not all at once at the end.
