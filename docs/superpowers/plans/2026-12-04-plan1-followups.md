# RigControl plan 1 — rulings and deferred follow-ups

Collected from the build ledger when plan 1 was merged (2026-12-04). Rulings are decisions made during the build on the owner's behalf; deferred items are reviewer findings judged minor, to triage when planning Plan 2.

## Rulings

| T5 / T13 | Server needs peers registry to "register joiner as a peer" | **Ruling R1** |
| T9 / peertest | fault-injection wrapper | **Ruling R2** |
| T15 / T16 | testenv.Group pairs "through the CLI" but group CLI commands arrive in T16 | **Ruling R3** |
Rulings:
- R1: T13 adds `Server.Peers *peers.Registry` (nil-safe) so /v1/pair/join can register the joiner — spec §6.1 requires both sides to know each other — cost if wrong: one field rename.
- R2: T9 may add `peertest.NewGroupWith(t, wrap func(name string, h http.Handler) http.Handler, names ...string)` for fault injection — plan says "http.Handler wrapper in the test" but peertest owns the servers — cost if wrong: small helper churn.
- R3: T15's `testenv.Group` pairs nodes via the local API HTTP routes (/local/group/create, /pair-code, /join) instead of CLI commands; T16's CLI tests then exercise the CLI path — T15 cannot depend on T16 — cost if wrong: none functionally.
- R4: Go install (T1 step 0) is done by the controller after owner approval, not by the implementer.
- Task 3: Ruling: Important #4 (ca.key/identity.key readable by local Users on Windows) — routed to Plan 2 (spec assigns data-dir ACL to service install); Task 18 README must state the interim limitation — owner is the only user of these PCs (spec §6.1) — cost if wrong: another local account could copy ca.key until Plan 2.
- Task 4: Ruling (plan-mandated Important): HMAC-of-code proofs let an active LAN relay brute-force the 8-char code (~39.6 bits) offline from one captured proof within the 10-min window, then join the group itself. Replace with a PAKE: CPace (filippo.io/cpace) with both TLS fingerprints bound as party identities; key-confirmation tags (HMAC-SHA256 under the CPace key) both ways; each host Respond counts as one of the 3 attempts. Spec §6.1's intent ("the code authenticates the exchange, bound to both cert fingerprints") is kept; the mechanism is upgraded — cost if wrong: one extra dependency and a two-round join (/v1/pair/start + /v1/pair/finish). If filippo.io/cpace is unavailable, implementer reports BLOCKED.
- Task 4: Ruling: accept filippo.io/cpace pseudo-version (2021, draft-haase-cpace-01, labelled experimental) — the alternative (HMAC of a 40-bit code) is offline-crackable; module is small, by a Go crypto maintainer, pinned in go.sum — cost if wrong: swap to another PAKE later; both ends of the group must update together.
- Task 5: Ruling: IPv6 ULA (fc00::/7) NOT auto-allowed — spec constraint lists RFC1918, link-local, loopback, allowlist only; owner can add ULA via allowlist — cost if wrong: IPv6-only LAN peers need an allowlist entry.
- Task 9: Ruling: reviewer Minor #5 (two remote paths mapping to one local file → concurrent writers on one .rcpart, mixed content can verify) upgraded to Important — violates global constraint "never leave a final-named file that failed verification"; Linux NAS sources with A.fits/a.fits make it realistic — cost if wrong: small extra check.
- Task 12: Ruling (plan-mandated Important #2): process-tree kill moved from Plan 2 into this task — Windows Job Object (KILL_ON_JOB_CLOSE) in a _windows.go file; `rc cancel`/--timeout on `cmd /c …` would otherwise leave work running while reporting cancelled — cost if wrong: small Windows-only file; Plan 2 keeps only the session-agent part.
- Task 12: Ruling (spec mismatch): single-file pull summary normalized to transfer.Summary (Copied/Skipped=1, Bytes) so job JSON has one summary shape.
- Task 12: Ruling: no KILL_ON_JOB_CLOSE — tree kill only on explicit cancel/timeout; normal completion leaves intentionally-started programs (e.g. NINA via 'cmd /c start') running — cost if wrong: an orphaned helper may outlive a normally-finished command.
- Task 13: Ruling (implementer concern 1, divergent lists from two CA holders): revocations are additive. A CA holder receiving a validly signed list with fingerprints it lacks (any version) merges the union, signs it as max(versions)+1, persists and gossips it; non-holders keep accepting only strictly newer lists. — cost if wrong: an extra version bump per merge.
- Task 13: Ruling (extends the additive-merge ruling, per review): non-holders accept a newer list only if it is a superset of their current fingerprints (else ignore — a holder merge will follow); CA holders receiving any valid list with fingerprints they lack merge union → max+1, sign, persist, gossip; SyncRevocations pulls when versions differ (not only when higher) so divergence is detected — cost if wrong: an un-revocation can never happen (by design: revocation is permanent; use rekey).
- Task 13: Ruling (amends sync): Info gains revocation_digest (hex SHA-256 of the sorted fingerprint list); SyncRevocations pulls when version OR digest differs, and pushes its own list back whenever it holds fingerprints the peer's list lacks (incl. Diverged) — cost if wrong: one extra small request per contact.
- Task 14: Ruling: Verify order signature → fingerprint → staleness → membership (safer than the notes' order; forged packets never yield ErrNotMember).
- Task 17: Ruling: accept snake_case JSON tags on transfer.Event/Summary/FileError (consistency with the project's JSON) and the service test update; -r always true is fine (Puller.Pull decides by stat).
- Task 17: Ruling: Ctrl+C detach → exit 0; a dropped follow stream (transport failure, job state unknown) → exit 3 with the same detached message/JSON — exec exit codes must never report success for an unknown outcome. Supersedes the controller note "dropped follow → exit 0".

## Carry-overs

- Task 3: minor (deferred): Revoke doesn't validate/normalize fp (32 lower hex); ApplyRevocations equal-version returns plain error (Task 13 gossip will need a sentinel or (false,nil) — CARRY to T13); Load regenerates identity if only identity.crt missing; Load doesn't check identity key/cert match; SignJoiner signs already-revoked keys; trust duplicates identity encode helpers (identity store non-atomic); writeAtomic no dir fsync; test gaps (ignored errs, joiner ca.key absent, CA change deletes ca.key, IsCA member rejected, rekey test muddied)
- CARRY to T13: pairing protocol is two rounds — POST /v1/pair/start {name, msg_a} -> {session, msg_b}; POST /v1/pair/finish {session, joiner_confirm} -> {member_cert, ca_cert, revocations, host_confirm}; host releases certs only after joiner_confirm verifies; joiner verifies host_confirm before AcceptMembership. Use the pairing package API from Task 4 fix round 1.
- Task 4: minor (deferred): JoinSession.Finish callable twice (CARRY T13: call once); window stays open after attempts exhausted; ErrBadProof unused; test gaps (2nd Confirm after bad tag, pre-Open session after Open, VerifyHost before Finish, ignored StartJoin errs); golang.org/x/crypto indirect dep is 2020 (bump to latest in T18)
- CARRY to T13: Window.Confirm(sessionID, joinerConfirm, joinerFP, hostFP) with fingerprints from the /finish TLS connection; joiner must check /finish server fingerprint == js.HostFP() (add a test); call JoinSession.Finish exactly once.
- Task 5: minor (deferred): peertest mutates TLS.Certificates after StartTLS; tests missing (IPv4-mapped cases, other-group member, client refusing TLS1.2); RejectsOutsiderServer asserts only err!=nil; netguard_test comment inaccurate; Member echoes raw x509 error to non-members; RawClient (InsecureSkipVerify) in non-test package; ClientTLSConfig doesn't pin the addressed machine's fingerprint (CARRY T15: proxy/dial should check the peer's fingerprint matches the registry entry).
- CARRY (T12, T15, all NewClient callers): call Client.Close() or reuse a client per peer; production clients must not leak.
- CARRY to T15: node name from hostname must be sanitized to the machine-name grammar (lower-case, invalid chars -> '-', trim) before use — Windows hostnames may contain '_'.
- CARRY to T15: service wiring must set peerapi Server.Transfer = cfg.Transfer (zero value = unlimited, no low-IO).
- CARRY to T9: FileStream contract — Trailer() valid only after EOF; changed=true unless trailer is "0"; short body → io.ErrUnexpectedEOF; mid-stream server error → read error (stream reset); OpenFile rejects offset > size.
- CARRY to T12: peerapi.NewClient should enable HTTP/2 health pings (Go 1.24+ http.Transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15s, PingTimeout: 10s}) so a dead Wi-Fi link is detected in ~25 s instead of ~3 min TCP keepalive (reported by T9 implementer).
- CARRY to T13: pairing (/v1/pair/*), promote and revocation routes are not Member-wrapped — they must write audit events themselves (peer name/fp from TLS cert, result, no secrets).
- ~~NEEDS -race before merge~~ — done 2026-12-05 with WinLibs GCC: `go test -race ./...` clean across the whole repo (Plans 1–3). It exposed one timing bug (update lock refreshed once past its limit), fixed.
- Task 12: Interface note: PullRunner.Dial is `func(machine string) (transfer.Source, func(), error)`; CARRY to T15: production Dial must not do network I/O (or must retry) — the Puller owns retries.
- Task 12: minor (deferred): exec start failure records ExitCode -1 (CARRY T17: CLI must map a negative/absent exit code to 1); all Submit errors → 400 (closed/mkdir should be 503/500); Cancel errors → 409 "exists" (wrong code meaning); client job ids not path-escaped; test gaps (server wait goroutine exit, Recursive:false, HTTP/2 assert in follow test, ping config); unchecked test results (jobs_test 109,149,65-67); redundant cmd.Cancel
- CARRY to T15: set Server.Pairing and Server.Peers before serving; after a successful join, fill the host peer's Addr from the address used to join; discovery (T14) refreshes Addr/LastSeen; CLI (T16) should refuse `group join` when this machine is already a CA holder of another group unless --force.
- CARRY to T15: whoever calls SyncRevocations must Gossip on RevocationsMerged; call SyncRevocations on contact with peers (e.g. when probing Info for `machines`, and on discovery of a member).
- CARRY to T18 README: Windows Firewall may prompt/block UDP 47801 and TCP 47800 on first run (Plan 2 installer adds rules).
- CARRY to T15 (from T14 review): discovery From/Port are unauthenticated hints — only update a peer's Addr after an mTLS Info call to that address returns the expected fingerprint (pin the TLS server fingerprint to Beacon.Fingerprint); peer identity is always the fingerprint, never the name.
- Task 14: minor (deferred): no start-up check that Options.Key matches Self() cert (replies fail silently); no tests for Query cap or wrong-nonce rejection; Self() must be goroutine-safe (CARRY T15); persistent non-closed read error spins; sig verify/x509 parse per LAN packet before rate limit (CPU on flood)

## Deferred minor findings

- Task 1: minor (deferred): root.go ignores io.WriteString error; config.Save not atomic (temp+rename); Load("") reads ./config.json; lower-case test trivially passes on empty hostname; --help test checks only --json
- Task 2: minor (deferred): VerifyMember uses ExtKeyUsageAny (EKU not enforced if used with InsecureSkipVerify); VerifyMember should reject IsCA/CA cert as member; key writes not atomic & don't tighten existing mode, stale ca.key survives SaveCA(nil key); Load* don't check key/cert match; test gaps (cert props, 0600, nil-key SignMember, ignored NewCA errs); no DNS-label validation of name
- Task 3: minor (deferred): Revoke doesn't validate/normalize fp (32 lower hex); ApplyRevocations equal-version returns plain error (Task 13 gossip will need a sentinel or (false,nil) — CARRY to T13); Load regenerates identity if only identity.crt missing; Load doesn't check identity key/cert match; SignJoiner signs already-revoked keys; trust duplicates identity encode helpers (identity store non-atomic); writeAtomic no dir fsync; test gaps (ignored errs, joiner ca.key absent, CA change deletes ca.key, IsCA member rejected, rekey test muddied)
- Task 3: minor (deferred): AcceptMembership accepts same-version list with different content (guard is <, not <=)
- Task 4: minor (deferred): Alphabet not pinned in tests; maxAttempts<=0 / NewWindow(nil) undocumented; '|' separator without length prefix
- Task 4: minor (deferred): JoinSession.Finish callable twice (CARRY T13: call once); window stays open after attempts exhausted; ErrBadProof unused; test gaps (2nd Confirm after bad tag, pre-Open session after Open, VerifyHost before Finish, ignored StartJoin errs); golang.org/x/crypto indirect dep is 2020 (bump to latest in T18)
- Task 5: minor (deferred): peertest mutates TLS.Certificates after StartTLS; tests missing (IPv4-mapped cases, other-group member, client refusing TLS1.2); RejectsOutsiderServer asserts only err!=nil; netguard_test comment inaccurate; Member echoes raw x509 error to non-members; RawClient (InsecureSkipVerify) in non-test package; ClientTLSConfig doesn't pin the addressed machine's fingerprint (CARRY T15: proxy/dial should check the peer's fingerprint matches the registry entry).
- Task 6: minor (deferred): failed-save atomicity untested; tests ignore errors (peers_test 301-302,319-320,364); coverage gaps (Upsert name/alias clashes, same-name diff-fp, Rename by alias, clear alias, -race); reinstalled machine with same name/new fp must be Removed before re-pair (document); Load doesn't normalize/validate file contents; Parse silently treats near-miss names (Astro_Rig:) as local (T16 could hint)
- Task 7: minor (deferred): invalid glob returns empty 200 (should be 400); writeFSError gaps (fs.ErrExist->409, ENOTDIR/non-empty dir/unreachable UNC -> 500, error text shows \?\ prefix); case-only rename impossible on Windows; symlink handling inconsistent List vs Stat; \.\ device paths pass through; recursive walk aborts on any non-permission error; network-drive probing unbounded; test gaps (LongPath unit, long-path recursive/mkdir/move/remove, permission-skip, invalid newer/glob, Remove ""/"." via API); audit of mutating fs ops is T10's job
- Task 7: minor (deferred): disks_windows doc comment misplaced; Move returns raw errno instead of *os.LinkError
- Task 8: minor (deferred): ChangedDuringRead test doesn't assert sha=="" and ignores io.Copy err; no shrinking-file test; NodeLimit test ignores io.Copy err; LowIOPriority path never exercised by tests; lowio End unlocks thread even if BACKGROUND_END fails; handleFSHash ignores r.Context(); Windows CreateFile can't open dirs so 'is a directory' 400 unreachable; very low limits pace in 256KiB bursts
- Task 8: minor (deferred): eofReader doesn't detect over-long body
- Task 9: minor (deferred): locked-file progress bytes double counted; FilesDone never reaches FilesTotal on partial runs; relPath rejections emit no file_error; one always-failing file w/o bytes can end tree as unreachable; TLS rejection retried then reported unreachable; one uncreatable dir aborts whole tree; unreachableError unwraps to os.ErrDeadlineExceeded; Events callback under lock (slow consumer stalls workers); test gaps (source changed between attempts, dst survives all-failed verification, mid-transfer unreachable, disk-full stop e2e, ignored errs 491-492); stale meta left if crash after rename
- Task 9: minor (deferred): successful listing doesn't touch() RetryWindow; walk has no visited set/depth cap (safe with fsops peers); makeDirs aborts whole pull on one uncreatable (now possibly empty) folder, 403 folder recreated empty; ToLower approximates NTFS case folding; stale comment puller.go:552; subfolder list error names root; file-vs-folder case clash not caught by collision check
- Task 10: minor (deferred): events written only after handler returns (no start record for long ops); Failures() not nil-safe; tests missing (keep==1, failure counting, write after Close, aborted); statusWriter records 1xx; doc mentions unimplemented byte count; any member can read full audit log (by design)
- Task 10: minor (deferred): on Windows a concurrent Read can block rotate's rename (os.Open lacks share-delete) — rotation delayed; unauthenticated 403 flood can push real events out of the 5-file window; read-error/invalid-JSON markers untested; r.TLS==nil reject branch untested; JSON body "body" key collides with marker; import grouping
- Task 11: minor (deferred): Wait returns running snapshot with nil err on Close (consider ErrClosed); pull job without runner stays non-terminal forever on Resume; follower EOFs on mgr.Done() possibly missing shutdown lines; output write / summary marshal errors dropped; real error after Cancel recorded cancelled; Prune holds m.mu across RemoveAll; zero Started/Finished timestamps printed; test gaps (queued exec resume, follow finished job, Close releases follower/Wait, 7-day boundary, ignored test errors)
- Task 11: minor (deferred): no round-trip test of Job with Started/Finished set; no dir fsync after rename; retention by folder mtime
- Task 12: minor (deferred): exec start failure records ExitCode -1 (CARRY T17: CLI must map a negative/absent exit code to 1); all Submit errors → 400 (closed/mkdir should be 503/500); Cancel errors → 409 "exists" (wrong code meaning); client job ids not path-escaped; test gaps (server wait goroutine exit, Recursive:false, HTTP/2 assert in follow test, ping config); unchecked test results (jobs_test 109,149,65-67); redundant cmd.Cancel
- Task 12: minor (deferred): Pull + PullFile double Stat / up to ~2x RetryWindow wait; silent attach-failure fallback to direct-child kill; cancel racing normal finish can kill survivors; test nits (unchecked WriteFile, non-atomic calls read, import grouping, slow tests ~15 s); Linux pgid path untested on Linux
- Task 13: minor (deferred): pairNames never shrinks for unfinished sessions (bounded); audit Peer on pair routes is caller-chosen CN (use 'unverified:' prefix or empty); register error string echoed in audit/response; failures after Confirm burn the code; /start accepts host's own name / names missing from registry, empty-fp registry entry adopts joiner fp; pairing handshake has no own timeout; Gossip drops per-peer errors (rc revoke can't report misses); test nits (comment trustapi_test 420, vacuous code check 513, no peerapi-level /finish from different key test)
- Task 13: minor (deferred): AcceptMembership checks only version, not superset — a re-pair with a holder on a diverged list could drop a revocation until next holder merge
- Task 14: minor (deferred): Self() signed per datagram (cache own fp); send silently drops ≥1400 bytes, signedBytes ignores marshal error; dead Timeout branch; Query swallows read errors; nil Self / mismatched Key not validated; Kind not validated; missing tests (non-member bad sig, own-fp ignore, Query dedupe, stale query unanswered, port conflict, future timestamp, long name size); sleep-based test timing; no SO_REUSEADDR
- Task 14: minor (deferred): no start-up check that Options.Key matches Self() cert (replies fail silently); no tests for Query cap or wrong-nonce rejection; Self() must be goroutine-safe (CARRY T15); persistent non-closed read error spins; sig verify/x509 parse per LAN packet before rate limit (CPU on flood)
- Task 15: minor (deferred; FINAL REVIEW should triage #1 and #11 first): (1) host learns no Addr for a joiner — heals via discovery or `rc add`; cheap fix: joiner sends its peer port in /v1/pair/finish, host records RemoteIP:port after a pinned Info; (2) fresh sighting replaces registry addr for probe without fallback; (3) Client.Close only closes idle conns (revoked in-flight streams finish); (4) callerName LookupAccount in accept loop; (5) CLI doesn't verify pipe server (Plan 2); (6) Linux chmod-after-listen window, callerName w/o SO_PEERCRED; (7) status/code mismatches (revoke w/o fp 409 bad_request, peers/add invalid name 502, join maps local errors to 403); (8) old group's registry entries stay as member:true after group change, learned() Upsert error ignored; (9) duplicated isSelf/default port, peer named like self shadowed; (10) test gaps (trailers via /m/, Reset on rekey/join, discovery restart, resumed ranged stream via proxy); (11) pairing window survives create --force/rekey
- Task 16: minor (deferred): --yes checked after node dial (node down → exit 1 not 2); mv compares names literally (aliases, bare dest message); disks exit 3 even for non-unreachable failures; group join --json may print null; humanSize '100.0 kB' inconsistent; ls dir names use local separator; printTable ignores write errors; test gaps
- Task 16: minor (deferred): node dying mid-request reports unreachable; join warning code always "warning"; partial-success disks warning path untested
- Task 17: minor (deferred): Linux CLI truncates remote exit codes >255 (256 → 0 false success); Ctrl+C handler only installed inside followJob (Ctrl+C during submit loses the ref); coverage gaps (dropped follow, ref line first in JSON, parseRate unit test, --limit/--glob/--newer/--checksum/--parallel unexercised, exec in rc log); push half of PushAndCpDirect may skip silently across volumes, leftover _ = lines; --detach --json uses {"job"} key like the final line; jobs/log don't validate machine names; jobs.go mixes commands with follow machinery (split follow.go); -r declared but unread
- Task 17: minor (deferred): no direct fake-WaitJob test of the running-snapshot branch; wait JSON branch discards writeLine error
- Task 18: minor (deferred): README pairing code shown as XXXX-XXXX (dashes optional); allowlist = allow_cidrs in config.json; exec remote codes 3/4 collide with table (point to --json); promote caveat beside 'CA key never sent'; portability test doesn't compile _test files; runtime.GOROOT deprecated
- Task 18: minor (deferred): README "copy the job: line" not exact for --detach/--json modes
- Final review: minor (deferred, not in fix wave): peer fs/file routes accept UNC paths (doc mismatch); in-flight pull keeps start-time address; silent clock-skew sensitivity; handleRevoke reports success when gossip reached nobody; push error says rc add on wrong PC; trust.persist crash window recovery note; child before AssignProcessToJobObject escapes; -race must run on a machine with cgo before rig use.
- Final fix wave: minor (deferred): OnPaired 15 s probe can re-add a machine forgotten/renamed within that window; CAHolder not cleared on rekey; TestJoinAt_ReportsListenAddress double-unlock on failure path; code-page chunk ending in a lead-like byte delays 1-3 bytes in live follow; repeated Upsert-conflict log per sighting for a same-name reinstalled machine
- Firewall follow-up: complete (commits df54776..2a82bf4, review Approved). minor (deferred): hint printed once per missing rule (2 lines); no env/test guard against real netsh in future tests; denied() fallback can print admin hint when elevated; netsh calls synchronous before 'started'; --json stderr routing and run-error path untested; existing same-name rule with different settings left alone (README note)

## Closed by Plan 2

- Data-dir ACL (ca.key/identity.key readable by local Users): closed. Commits 15cbdab, 88e3f88..5ee90d8 (lockdown), cfa071a (install applies it).
- Pipe squatting / CLI doesn't verify the pipe server (Task 15 #5): closed. Commits 15cbdab (pipe owner check), 5c7b836..ed822b7 (agent pipe server check), e22a7a0.
- callerName cache / LookupAccount in accept loop (Task 15 #4): closed by Plan 2 (pipe caller identity handled in the new pipe code, 15cbdab).
- Process-tree kill, `exec --as user`, `start`, `ps`, `kill`, `info`, `power`, `update`, screenshot and input: delivered (see `git log 6b1b7f6`).

## Plan 2 deferred minors

Accepted risk R12: the data-folder lockdown assumes no hostile second Windows account on the PC (by-name races and pre-opened handles by a pre-creator are not defended); owner is the only user.

Task 1: ToAbsolute test recomputes formula; ParseKeys accepts a+b / ctrl+ctrl and cannot express '+'; no W==1 test; VK_ underscore names.
Task 2: GetDIBits with bitmap selected into DC; GetThreadDesktop==0 treated as restored; desktop handle leak on restore failure; bgraToRGBA untested; extended-key list incomplete; INPUT layout 64-bit only; partial SendInput batch can leave keys stuck.
Task 3: exit code 259 ambiguity in Kill; nil Monitors marshals null; PID-reuse flake risk in kill test; MaxUint32+1 literal won't compile on 32-bit; IsProcessCritical failure indistinguishable from critical.
Task 4: desktop tests in system_test.go; scrubInput only exact key "text"; desktop validation errors give 500 not 400; missing tests (oversize input, Monitors error fallback, screenshot audit monitor).
Task 5: screenshot default name has 1 s resolution; kill Use string clunky; os.Chdir in test; no default --monitor / kill --json tests; defaults built before options override; machineArg may duplicate alias resolution.
Task 6: tokenClosed check fooled by handle reuse; tree walk misses orphaned grandchildren and children spawned after the snapshot (manual checklist).
Task 7: Kill error discarded; empty Machine text; fakeProc.killed unsynchronised.
Task 8: loadConfig before runSCM gives SCM 1053 on bad config; StartPending lacks WaitHint/CheckPoint; request-channel close without Stop; Server wiring only indirectly tested.
Task 9: SpawnAgent closes process handle before supervisor reopens it (PID-reuse window); predictable agent pipe name allows local DoS squatting; supervisor kills agent PID after a watch error (PID-reuse window); peer input route limit vs agent 64 KiB limit.
Task 10: SecureDataDir failure only logged (service continues); SeTakeOwnership/SeRestore not enabled; refused (junction) data dir still lets service.log open through it (R12).
Task 11: firewall removal uses current ports (old rules left if port changed); install doesn't roll back the exe if the new service fails to start; stored data_dir in config.json overrides --data-dir for purge; duplicate firewall warning under --json; parent path components not link-checked (R12).
Task 12: AdjustTokenPrivileges ERROR_NOT_ALL_ASSIGNED unchecked; force=false shutdown can hang on an app refusing to close; empty peer name in reason; 202 status not asserted; time-based NeedsYes test.
Task 13: reboot or helper kill during the health window gives no rollback (checklist 34); refused uploads still sent in full; /v1/version polling audit noise; HoldLock without O_EXCL; build that can't run `service swap` logs nothing; Discard doesn't verify staged SHA; empty oldSHA gives false "rolled back".

## Plan 3 deferred (viewer)

Rulings made during the Plan 3 build, then reviewer findings judged minor.

### Rulings

- R1: live-view monitor index = index in `desktop.Monitors()`; the DXGI capturer picks the output whose rect matches.
- R2: the viewer back end takes monitor rects from the node's SysInfo (cached, refreshed on an unknown index or every 30 s).
- R3: viewer cookie is named `rcv_<port>` so several windows sharing a WebView2 cookie jar do not lock each other out.
- R4: `config.Resolve` lives in internal/config and the viewer uses it; the CLI switch-over came with Task 11.
- R5: live streams use a separate per-peer transport with 256 KiB stream / 1 MiB connection windows, so frames never queue for seconds.
- R6: running-job progress comes from `jobs.Job.Progress` (bytes and files done/total), which the main window reads.
- R7: a running `rc.exe` no longer blocks install; it is renamed aside to `rc.exe.old`.
- R8: in the file manager, copying a folder puts it inside the target (`<dir>/<name>`, like Explorer), unlike a bare `rc cp folder dst`; if the folder already exists there the viewer asks before merging.

### Minor items (deferred)

- Task 1: extra payload copy in `Writer.send`; dead code in `TestReader_LargeDeclaredLengthShortData`.
- Task 2: GDI raw diff includes the alpha byte (possible spurious dirty tile); no direct test of still frame giving nil and no allocation.
- Task 3: a failed DXGI retry (e.g. access lost at the logon screen, format error, unsupported on RDP or basic adapter) recreates the GDI capturer and resends a full frame every 2 s; keep the GDI capturer across failed retries. Fixed in the final-review fix wave: GDI stays alive during a DXGI trial and is closed only after DXGI delivers its first image; `DXGI_ERROR_UNSUPPORTED` / `E_ACCESSDENIED` from creation back off 60 s.
- Task 3: about 2 x 8 MB copy per changed DXGI frame (reuse buffers); `ensureStaging` leaves staging set with a nil surface on a QI failure.
- Task 4: ignored `Apply` return values in tests.
- Task 5: rejected input events are dropped silently (no count for the audit); the thumbnail test bypasses Local's capture-then-scale.
- Task 6: no test asserts the Write error itself; screen-stream session id equality untested; Write may block up to 1 s on the error path.
- Task 7: restore overwrites a later admin or GPO change of the SAS policy; the record is saved even if SetSASPolicy fails; uninstall human output order and the restore step are not printed; status label alignment; `ctrl+ctrl+alt+del` takes the SAS path.
- Task 8: window size is not saved on close (go-webview2 has no size getter); `Settings.Save` merges over defaults on a non-ENOENT read error; rcviewer ignores `unreadable` (no notice).
- Task 10: true full screen needs host `ContainsFullScreenElementChanged` handling; `document.title` is not reflected in the native title bar; a size-hook miss returns 0 instead of DefWindowProc; `SetWindowLongPtrW` is missing on 386 (viewer is amd64-only); the Pause chord releases a user-held Ctrl early; the reflection is tied to the pinned go-webview2 layout.
- Task 12: rename-aside error message drops `rerr`; "removed shortcut" is printed even on a warning; no real CopyFile rename-aside test; `powershell` was resolved via PATH (fixed in the final-review fix wave: System32 full path); curly quotes are not doubled in `psQuote`.
- Task 11: `same_location` compares paths case-insensitively, also Linux paths; the delete count lists the whole tree (risks the 8 s timeout on a huge folder); `getAllJobs` fetches all jobs every second while one runs; the viewer adds no path checks of its own for rename/delete (the node refuses relative paths); rename can move folders via the API; the merge prompt also fires when `<dir>/<name>` is a file or symlink; Stat→job race (benign).
- Final review (Plan 3): an in-flight periodic monitor-rect refresh can overwrite a newer rect from the stream's 'H' header right after a display change (clicks off until the next 30 s refresh) — add a generation counter.

## Setup (RigControl-Setup.exe) deferred

- The setup reads its own exe once from where it was started (e.g. Downloads) before copying it into its protected work folder.
- `--uninstall` returns at once (it relaunches from a temp copy), so tools that wait on the quiet uninstall string see it finish early.
- Over-the-shoulder elevation records the approving admin account as the allowed user (same as install.bat).
- Exe file version resources show 0.0.0.0; Installed apps shows the real version.
- Downgrade check only sees the Installed-apps entry (none if installed with `rc service install` directly); DisplayVersion refreshes when the service restarts.
- A non-elevated process can pre-create the `Global\RigControlSetup` mutex and block the setup (denial only).
- RigControl.tmp reset opens with READ_CONTROL, which a hostile DACL could deny (needs SeBackup); the setup then stops safely.
- The work-folder final-path check is strict: Program Files reached via subst/mapped drive would make the setup stop.
- `finalPath` uses a fixed 32768-unit buffer.

## Easy pairing deferred

- A LAN device can keep join requests paused (3 dropped requests every ~10 min) or use up the 20-a-minute nonce budget: denial of service only, accepted; the pause is in memory and `rc group pair`/`join <ip> <code>` keep working.
- Drops counted during a pause can re-trigger the next pause early.
- A revoked but unexpired member could still be shown as the proven main PC to a group-less querier (no revocation list there); only CLI name picks redirect.
- A request approved before this PC started its own join, then both confirmed at the same moment, could still cross (very unlikely).
- Hidden-window polling may slow to ~1/min after 5 min (Chromium throttling); main window flash relies on document.hidden only.
- `nearby()` labels a row "group of <main>" from the row's own unverified Group claim; the verified main PC's own row reads "in another group".


## Owner's requests for 2026-12-06

Both done in 0.3.5 (progress: the node's counts were right; the viewer now shows files, speed and time left, the job's glob, never steps back, and sizes match the CLI, which now counts in 1024s; 30 fps added, not yet measured on the N100 rig).

1. **Transfer progress bar shows "random things", not real progress** (viewer
   main window, Transfers box; seen on `rc push ... --glob masterFlat*`, 25
   files of ~311 MB, 4 in parallel: the line read "3.2 GB / 7.8 GB · 41%"
   while more files than that had landed). Code: `renderJobs` in
   `internal/viewer/ui/main.js` reads `j.progress || j.summary` with
   `bytes_done ?? bytes` / `bytes_total`. Find where the pull job fills
   `bytes_done` (with --parallel, partly copied files, retries, skipped
   files) and make the bar monotonic and true; add a test that replays a
   parallel job's progress updates.
2. **Add a 30 fps option** to the session window's FPS list (now 5/10/20).
   Touches: `internal/screen/stream.go` Options.Validate ("5, 10 or 20"),
   `internal/viewer/settings.go` (fps whitelist and comment),
   `internal/viewer/ui/session.html` (#selFPS), `session.js` (saved-setting
   check `[5, 10, 20]`), plus their tests and the README/spec mentions.
   Check the N100 rig keeps up at 30 fps (capture + encode time per frame).
