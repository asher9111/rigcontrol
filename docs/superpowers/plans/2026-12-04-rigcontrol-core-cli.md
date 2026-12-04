# RigControl — Plan 1 of 3: Core + CLI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A working `rc.exe` that runs in the foreground (`rc service run`) on each PC, forms a trusted household group, finds machines, lists disks and files, runs reliable resumable verified transfers (pull/push/A→B) and remote commands as background jobs, all driven from a CLI with `--json` output.

**Architecture:** One Go binary. `rc service run` starts the node: an HTTP/2 mTLS peer API (TCP 47800), UDP discovery (47801), a job manager and an audit log; the CLI talks only to its **local** node over a named pipe and the node proxies `/m/{machine}/…` to peers. Every transfer is a *pull job on the destination machine* (push = destination pulls from caller; `cp A B` = B pulls from A), so there is one transfer engine.

**Tech Stack:** Go ≥ 1.24, stdlib `crypto/tls`/`net/http` (HTTP/2), `github.com/spf13/cobra`, `github.com/Microsoft/go-winio` (named pipe), `golang.org/x/sys/windows`, `golang.org/x/time/rate`.

**Spec:** `docs/specs/2026-12-04-rigcontrol-design.md`

**The three plans:** the spec is three subsystems, each shippable on its own:
1. **This plan — core + CLI** (portable code + disks). Usable by running `rc service run` in a console on each PC.
2. **Plan 2 — Windows integration:** service install/uninstall/status, data-dir ACL + firewall rule, session agent, `exec --as user`, `start`, `ps`/`kill`/`info`, `screenshot`/`click`/`move`/`scroll`/`type`/`key`, `power`, `update`, process-tree kill.
3. **Plan 3 — viewer:** Wails app (style C), live screen streaming, file manager window.
Plans 2 and 3 are written after this one ships, against the code as it then exists.

## Global Constraints

- Peer API: HTTP/2 over **mutual TLS 1.3** only (`MinVersion: tls.VersionTLS13`), default TCP **47800**; discovery UDP **47801**; both configurable.
- Identity keys **Ed25519**. Pairing code: **8 characters**, valid **10 minutes**, max **3 attempts**.
- **The CA key is never sent to a joining machine**; only `promote` copies it.
- LAN-only: accept peers only from RFC1918, link-local, loopback, or the config allowlist.
- No passwords anywhere.
- SHA-256 per file; mismatch → retry the file **up to 3 times**; never leave a final-named file that failed verification; temp file is `<dest>.rcpart`.
- Folder transfers: default **4** files in parallel; skip-if-identical by size+mtime, `--checksum` for full compare.
- Audit log JSON-lines, rotated **10 MB × 5**.
- Jobs: finished jobs kept **7 days**; Ctrl+C or dropped connection detaches, never cancels.
- Exit codes: **0** ok, **1** error, **2** usage, **3** machine unreachable, **4** partial transfer failure; `exec`/`wait` on an exec job exit with the remote command's code.
- Every CLI command supports `--json` (one JSON document; long operations emit JSON-lines events).
- Data dir default `C:\ProgramData\RigControl` (override `--data-dir` / `RC_DATA_DIR`); pipe `\\.\pipe\rigcontrol` (override `--pipe`).
- Windows-only code lives in `*_windows.go` files behind portable interfaces; `GOOS=linux go build ./...` must succeed (NAS path).

## Review Focus

1. **Wi-Fi drops mid-way through a large folder pull** → the job keeps retrying, resumes partial files from `.rcpart`, and ends with every file verified. Test: Task 9 `TestPullTree_ConnectionDrops`.
2. **A FITS frame is still being written by the imaging software** (locked, or growing while read) → reported as locked/changed, never saved as a truncated "good" file. Tests: Task 8 `TestFileHandler_Locked`, Task 9 `TestPullFile_SourceChangedDuringRead`.
3. **Paths with spaces, non-ASCII names, and >260 characters** → listed and transferred correctly. Test: Task 9 `TestPullTree_UnicodeAndLongPaths`.
4. **Re-running the same pull the next night** (sync) → already-copied identical files are skipped, not re-sent. Test: Task 9 `TestPullTree_SkipsIdentical`.
5. **Ctrl+C or a shell timeout during `rc pull`** → the job continues; `rc wait` later reports it done. Test: Task 17 `TestE2E_DetachAndWait`.

---

## File Structure

```
go.mod
cmd/rc/main.go                      entry: os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
internal/config/config.go           Config struct, Default, Load, Save
internal/identity/identity.go       keys, self-signed cert, CA, sign, verify, fingerprint
internal/identity/store.go          PEM persistence
internal/trust/trust.go             group State: CA, member cert, revocation list
internal/pairing/pairing.go         codes, HMAC proofs, one-time window
internal/netguard/netguard.go       private-address check, listener wrapper
internal/peers/peers.go             peer registry (peers.json)
internal/rpath/rpath.go             "machine:path" parsing
internal/fsops/fsops.go             list/stat/mkdir/move/remove, long paths
internal/fsops/longpath_windows.go  \\?\ prefixing (other OS: longpath_other.go)
internal/disks/disks_windows.go     drive enumeration (disks_other.go: statfs "/")
internal/peerapi/server.go          TLS configs, mux, member middleware, errors, /v1/info
internal/peerapi/client.go          Client + Error
internal/peerapi/fs.go              /v1/disks, /v1/fs/* handlers + client methods
internal/peerapi/file.go            /v1/fs/file, /v1/fs/hash (sender side)
internal/peerapi/jobs.go            /v1/jobs* handlers + client methods
internal/peerapi/trustapi.go        /v1/pair/join, /v1/trust/* handlers + client methods
internal/peerapi/peertest/peertest.go  in-memory group of TLS test servers
internal/lowio/lowio_windows.go     background I/O priority (lowio_other.go: no-op)
internal/transfer/puller.go         PullFile, PullTree, retries, verify
internal/audit/audit.go             JSON-lines log with rotation
internal/jobs/jobs.go               Manager, Job, persistence, output logs
internal/runners/runners.go         PullRunner, ExecRunner (own package: avoids a jobs→transfer→peerapi→jobs import cycle)
internal/discovery/discovery.go     signed beacons, broadcast/listen
internal/localapi/localapi.go       local routes + /m/{machine} proxy
internal/localapi/listen_windows.go named pipe (listen_other.go: unix socket)
internal/service/service.go         Start/Stop wiring
internal/testenv/testenv.go         start real nodes in-process, run CLI against them
internal/cli/*.go                   cobra commands, render (table/json), exit codes
README.md
```

---

### Task 1: Project scaffold and config

**Files:**
- Create: `go.mod`, `cmd/rc/main.go`, `internal/config/config.go`, `internal/cli/root.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `type Config struct { Name string; DataDir string; Pipe string; Port int; DiscoveryPort int; AllowCIDRs []string; Transfer TransferConfig; AllowedSIDs []string }` with JSON tags in snake_case.
  - `type TransferConfig struct { SendLimitBps int64; LowIOPriority bool; Parallel int }`
  - `func Default() Config` — Name = lower-cased `os.Hostname()`, DataDir from `RC_DATA_DIR` or `C:\ProgramData\RigControl` (`/var/lib/rigcontrol` elsewhere), Pipe `\\.\pipe\rigcontrol`, Port 47800, DiscoveryPort 47801, Transfer{0, true, 4}.
  - `func Load(dataDir string) (Config, error)` — reads `<dataDir>/config.json` over Default(); missing file → Default with DataDir set.
  - `func (c Config) Save() error`
  - `func cli.Execute(args []string, stdout, stderr io.Writer) int` (root command only for now; `--json`, `--data-dir`, `--pipe` persistent flags).

- [ ] **Step 0: Prerequisite** — Go is not installed on the dev PC. Ask the owner before running `winget install GoLang.Go`, then confirm `go version` prints ≥ 1.24.
- [ ] **Step 1: `git init`, `go mod init rigcontrol`.** Add `.gitignore` with `.superpowers/`, `*.exe`.
- [ ] **Step 2: Write failing tests** `TestDefault_Values` (Port 47800, DiscoveryPort 47801, Parallel 4, LowIOPriority true, Name lower-case) and `TestLoad_OverlaysFile` (file with `{"port":5000}` → Port 5000, DiscoveryPort still 47801) and `TestSaveLoad_RoundTrip`.
- [ ] **Step 3: Run** `go test ./internal/config/` → FAIL (undefined).
- [ ] **Step 4: Implement** config and the root command; `main.go` calls `cli.Execute`.
- [ ] **Step 5: Run** `go test ./...` and `go build ./cmd/rc` → PASS, `rc --help` prints usage.
- [ ] **Step 6: Commit** `feat: scaffold rc binary and config`.

### Task 2: Identity and certificates

**Files:** Create `internal/identity/identity.go`, `internal/identity/store.go`; Test `internal/identity/identity_test.go`

**Interfaces:**
- Produces:
  - `type Identity struct { Key ed25519.PrivateKey; Cert *x509.Certificate }` — Cert is self-signed until joined, then the CA-signed member cert.
  - `func Generate(name string) (*Identity, error)` — self-signed, CN = name, 20-year validity.
  - `func Fingerprint(pub ed25519.PublicKey) string` — first 16 bytes of SHA-256 of the raw public key, lower-case hex (32 chars). Key-based so a re-signed cert of a revoked key stays revoked.
  - `type CA struct { Key ed25519.PrivateKey; Cert *x509.Certificate }`
  - `func NewCA(group string) (*CA, error)` — IsCA, KeyUsageCertSign.
  - `func (ca *CA) SignMember(pub ed25519.PublicKey, name string) (*x509.Certificate, error)` — ExtKeyUsage ServerAuth+ClientAuth, DNSNames = [name].
  - `func VerifyMember(cert, caCert *x509.Certificate, revoked map[string]bool) error` — returns `ErrNotMember` or `ErrRevoked`.
  - `func SaveIdentity(dir string, id *Identity) error` / `LoadIdentity(dir string) (*Identity, error)` → `identity.key` (PKCS#8 PEM), `identity.crt`. `SaveCA`/`LoadCA` → `ca.crt`, `ca.key` (key file optional: `LoadCA` returns CA with nil Key when only `ca.crt` exists).

- [ ] **Step 1: Write failing tests:** `TestSignedMemberVerifies`, `TestSelfSignedIsNotMember` (ErrNotMember), `TestOtherCAIsNotMember`, `TestRevokedFingerprintRejected` (ErrRevoked), `TestFingerprintStableAcrossResign` (same key signed twice → same fingerprint), `TestStoreRoundTrip`, `TestLoadCA_CertOnly` (Key nil).
- [ ] **Step 2: Run** `go test ./internal/identity/` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(identity): ed25519 identities and group CA`.

### Task 3: Trust state and revocation list

**Files:** Create `internal/trust/trust.go`; Test `internal/trust/trust_test.go`

**Interfaces:**
- Consumes: Task 2.
- Produces:
  - `type RevocationList struct { Version int; Fingerprints []string; Sig []byte }` — `func (rl *RevocationList) Sign(caKey ed25519.PrivateKey)`, `func (rl RevocationList) Verify(caCert *x509.Certificate) error` (signature over canonical JSON of Version+Fingerprints).
  - `type State struct` (mutex-guarded; fields unexported) with:
    `func Load(dir, name string) (*State, error)` (generates identity on first run),
    `Identity() *identity.Identity`, `Fingerprint() string`, `CACert() *x509.Certificate`, `IsMember() bool`, `IsCAHolder() bool`,
    `CreateGroup(group string, force bool) error` (error `ErrAlreadyInGroup` unless force; self-signs member cert),
    `Rekey() error` (CA holder only: new CA, re-sign self, empty revocation list),
    `SignJoiner(pub ed25519.PublicKey, name string) (*x509.Certificate, error)` (CA holder only, else `ErrNotCAHolder`),
    `AcceptMembership(memberCert, caCert *x509.Certificate, rl RevocationList) error` (used by the joiner),
    `AcceptCAKey(key ed25519.PrivateKey) error` (promote: key must match CACert public key),
    `Revoke(fp string) (RevocationList, error)` (CA holder only; refuses own fingerprint),
    `ApplyRevocations(rl RevocationList) (changed bool, err error)` (accept only if valid signature and higher Version),
    `Revocations() RevocationList`,
    `VerifyPeer(cert *x509.Certificate) error`.
  - Persistence in `dir`: identity files, `ca.crt`, `ca.key` (holder only), `revocations.json`.

- [ ] **Step 1: Write failing tests:** `TestCreateGroup_MakesSelfMember`, `TestCreateGroup_RefusesTwice`, `TestSignJoiner_NonHolderRefused`, `TestJoinerVerifiesAgainstHolder` (holder signs joiner; each VerifyPeer's the other), `TestRevoke_BlocksPeer`, `TestRevoke_ResignedSameKeyStillBlocked`, `TestApplyRevocations_RejectsOlderOrForged`, `TestAcceptCAKey_RejectsWrongKey`, `TestRekey_OldMembersRejected`, `TestStatePersistsAcrossLoad`.
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(trust): household group state and revocation`.

### Task 4: Pairing codes and proofs

**Files:** Create `internal/pairing/pairing.go`; Test `internal/pairing/pairing_test.go`

**Interfaces:**
- Produces:
  - `const Alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"`; `func NewCode() string` (8 chars, crypto/rand).
  - `func JoinerProof(code, joinerFP, hostFP string) []byte` = HMAC-SHA256(key=code, "rc-pair-v1|joiner|"+joinerFP+"|"+hostFP).
  - `func HostProof(code, hostFP, joinerFP string) []byte` = HMAC-SHA256(key=code, "rc-pair-v1|host|"+hostFP+"|"+joinerFP).
  - `type Window struct` with `func NewWindow(now func() time.Time) *Window`, `Open(ttl time.Duration, maxAttempts int) string`, `Check(proof []byte, joinerFP, hostFP string) (code string, err error)` — errors `ErrNoCode`, `ErrExpired`, `ErrBadProof`, `ErrTooManyAttempts`; success or the 3rd failure closes the window. Comparison with `hmac.Equal`.

The fingerprints in the proofs are the ones each side *saw on the TLS connection*, so a relay in the middle produces mismatched proofs.

- [ ] **Step 1: Write failing tests:** `TestNewCode_LengthAndAlphabet`, `TestCheck_Success_ClosesWindow` (second use → ErrNoCode), `TestCheck_ThreeBadAttemptsClose` (3rd → ErrTooManyAttempts, then correct proof → ErrNoCode), `TestCheck_Expired` (fake clock +10m1s), `TestCheck_SwappedFingerprintsFail` (relay simulation).
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(pairing): one-time codes with mutual HMAC proofs`.

### Task 5: Peer API core, LAN guard, test group helper

**Files:** Create `internal/netguard/netguard.go`, `internal/peerapi/server.go`, `internal/peerapi/client.go`, `internal/peerapi/peertest/peertest.go`; Test `internal/netguard/netguard_test.go`, `internal/peerapi/server_test.go`

**Interfaces:**
- Consumes: Task 3 `trust.State`.
- Produces:
  - `func netguard.Allowed(ip net.IP, extra []*net.IPNet) bool`; `func netguard.WrapListener(l net.Listener, extra []*net.IPNet) net.Listener` (closes disallowed connections before TLS).
  - `func peerapi.ServerTLSConfig(st *trust.State) *tls.Config` — TLS 1.3, `ClientAuth: tls.RequireAnyClientCert`, NextProtos `h2`. Membership is checked per route (pairing routes accept non-members).
  - `func peerapi.ClientTLSConfig(st *trust.State) *tls.Config` — verifies server cert with `st.VerifyPeer` in `VerifyConnection`.
  - `type Server struct { Trust *trust.State; Self Info; Mux *http.ServeMux }`; `func NewServer(st *trust.State, self Info) *Server`; `func (s *Server) Member(h http.HandlerFunc) http.Handler` (403 `not_member`/`revoked`, puts `Peer{Name, FP}` in context); `func PeerFrom(ctx) Peer`.
  - `type Info struct { Name, Fingerprint, Version, OS string; RevocationVersion int }` served at `GET /v1/info` (member only).
  - Error body `{"error":{"code":"…","message":"…"}}`; `func WriteError(w, status int, code, msg string)`; codes: `bad_request`, `not_found`, `exists`, `locked`, `changed`, `not_member`, `revoked`, `forbidden`, `internal`.
  - `type Client struct { Base string; HTTP *http.Client }`; `func NewClient(st *trust.State, addr string) *Client`; `func (c *Client) Info(ctx) (Info, error)`; `type Error struct { Status int; Code, Message string }` (implements error); `func IsUnreachable(err error) bool` (dial/timeout errors).
  - `peertest.NewGroup(t *testing.T, names ...string) []*Node` — `Node{ Name string; Trust *trust.State; Server *peerapi.Server; URL string; Addr string }`, `func (n *Node) Client(to *Node) *peerapi.Client`, `peertest.Outsider(t, name) *Node` (valid identity, not in group). Servers are `httptest.NewUnstartedServer` with `EnableHTTP2 = true`, `ServerTLSConfig`, `StartTLS`.

- [ ] **Step 1: Write failing tests:** netguard `TestAllowed` table (10.x, 172.16.x, 192.168.x, 169.254.x, 127.0.0.1, ::1, fe80:: → true; 8.8.8.8, 2001:4860:: → false; 8.8.8.8 with allowlist 8.8.8.0/24 → true). peerapi `TestInfo_MemberToMember` (asserts `resp.Proto == "HTTP/2.0"` on the raw client), `TestInfo_OutsiderRejected` (Error.Code `not_member`), `TestInfo_RevokedRejected`, `TestClient_RejectsOutsiderServer`, `TestTLS13Only`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `feat(peerapi): mTLS HTTP/2 peer API core`.

### Task 6: Peer registry and path parsing

**Files:** Create `internal/peers/peers.go`, `internal/rpath/rpath.go`; Tests alongside.

**Interfaces:**
- Produces:
  - `type Peer struct { Name, Alias, Fingerprint, Addr string; LastSeen time.Time }`
  - `peers.Load(dir string) (*Registry, error)` (`peers.json`); `(*Registry) Upsert(p Peer) error`, `Resolve(nameOrAlias string) (Peer, error)` (case-insensitive; `ErrUnknownMachine`), `Rename(name, alias string) error` (alias must be unique), `All() []Peer`, `Remove(name string) error`.
  - `rpath.Parse(arg string) (machine, path string, err error)`: `X:\…` or `X:` with a single letter → local (machine ""); `name:rest` where name matches `^[a-z0-9][a-z0-9-]{1,62}$` (case-insensitive, returned lower-case) → remote; relative paths → local. Machine names are ≥ 2 chars, so drive letters are never machine names.

- [ ] **Step 1: Write failing tests:** `TestParse` table: `C:\x`→("", `C:\x`); `astrorig:D:\NINA`→("astrorig", `D:\NINA`); `AstroRig:D:\a b`→("astrorig", `D:\a b`); `.\night`→("", `.\night`); `night`→("", `night`); `x:foo`→("", `x:foo`); `astrorig:`→ error. Registry: `TestResolveByAlias`, `TestRenameDuplicateAlias`, `TestPersist`.
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat: peer registry and machine:path parsing`.

### Task 7: Disks and file operations

**Files:** Create `internal/fsops/fsops.go`, `internal/fsops/longpath_windows.go`, `internal/fsops/longpath_other.go`, `internal/disks/disks_windows.go`, `internal/disks/disks_other.go`, `internal/peerapi/fs.go`; Tests `internal/fsops/fsops_test.go`, `internal/peerapi/fs_test.go`

**Interfaces:**
- Produces:
  - `type disks.Disk struct { Root, Label, Type, FS string; Free, Total uint64; Transferable bool }` JSON snake_case; Type ∈ `fixed|removable|network|cdrom|ram|unknown`; Transferable = fixed or removable. `func disks.List() ([]Disk, error)` (Windows: `GetLogicalDrives`, `GetDriveType`, `GetVolumeInformation`, `GetDiskFreeSpaceEx`; a drive that errors, e.g. empty card reader, is listed with zero sizes, not fatal).
  - `type fsops.Entry struct { Name, Path string; Size int64; Mtime time.Time; IsDir bool }`
  - `type fsops.ListOptions struct { Glob string; Newer time.Duration; Recursive bool; Now func() time.Time }`
  - `fsops.List(root string, o ListOptions) ([]Entry, error)` — Glob matches base name (case-insensitive on Windows); Newer filters files by mtime; dirs listed only when not recursive; Path is absolute.
  - `fsops.Stat(path) (Entry, error)`, `fsops.Mkdir(path) error` (MkdirAll), `fsops.Move(src, dst string) error` (`ErrExists` if dst exists), `fsops.Remove(path string, recursive bool) error`.
  - `fsops.LongPath(p string) string` — Windows: `\\?\` prefix for absolute paths (UNC → `\\?\UNC\`), identity elsewhere. All fsops calls use it.
  - Peer routes (member only): `GET /v1/disks`, `GET /v1/fs/list?path=&glob=&newer=&recursive=1`, `GET /v1/fs/stat?path=`, `POST /v1/fs/mkdir {"path"}`, `POST /v1/fs/move {"src","dst"}`, `POST /v1/fs/remove {"path","recursive"}`; not-found → 404 `not_found`, exists → 409 `exists`.
  - Client methods: `Disks(ctx) ([]disks.Disk, error)`, `List(ctx, path string, o fsops.ListOptions) ([]fsops.Entry, error)`, `Stat`, `Mkdir`, `Move`, `Remove`.

- [ ] **Step 1: Write failing tests:** `TestList_GlobNewerRecursive` (tree with `a.fits` (now-1h), `b.fits` (now-30h), `sub/c.FITS` (now-2h), `d.txt`; Glob `*.fits`, Newer 18h, Recursive → `a.fits`, `sub/c.FITS`), `TestList_LongPath` (create a 300-char path, List and Stat succeed), `TestMove_RefusesExisting`, `TestDisks_ListHasSystemDrive` (Windows-only build tag: some Disk with Root `C:\` and Type `fixed`), `TestPeerFS_ListAndStatOverTLS` (peertest group), `TestPeerFS_NotFound`.
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat: disks and remote file operations`.

### Task 8: Sender side — file streaming, hashing, throttle, low I/O

**Files:** Create `internal/peerapi/file.go`, `internal/lowio/lowio_windows.go`, `internal/lowio/lowio_other.go`; Test `internal/peerapi/file_test.go`

**Interfaces:**
- Consumes: Task 5 server, Task 7 fsops.
- Produces:
  - `GET /v1/fs/file?path=&offset=&limit=` — headers `X-RC-Size`, `X-RC-Mtime` (RFC3339Nano); body from `offset`; HTTP trailers `X-RC-SHA256` (hex of whole file, only when offset = 0) and `X-RC-Changed: 1` when size or mtime differ after reading. Open with share-read only; a sharing violation → 423 `locked`. `limit` (bytes/s) is min'd with the node's `Transfer.SendLimitBps` (0 = unlimited) using `golang.org/x/time/rate`. The streaming goroutine runs under `lowio.Begin()/End()` when `Transfer.LowIOPriority`.
  - `GET /v1/fs/hash?path=` → `{"sha256","size","mtime"}`.
  - `func lowio.Begin() (end func())` — Windows: `runtime.LockOSThread` + `SetThreadPriority(THREAD_MODE_BACKGROUND_BEGIN)`; end reverses both. Other OS: no-op.
  - `Server` gains `Transfer config.TransferConfig`.
  - Client: `OpenFile(ctx, path string, offset, limitBps int64) (*FileStream, error)` with `FileStream{ Body io.ReadCloser; Size int64; Mtime time.Time; Trailer func() (sha string, changed bool) }`; `Hash(ctx, path) (sha string, size int64, mtime time.Time, err error)`.

- [ ] **Step 1: Write failing tests:** `TestFile_FullWithTrailerHash`, `TestFile_OffsetResumesNoHash`, `TestFile_Locked` (Windows tag: hold file open with `FILE_SHARE_NONE` via `windows.CreateFile`; expect Error.Code `locked`), `TestFile_ChangedDuringRead` (test hook `peerapi.afterOpenHook` appends to the file → trailer changed=true), `TestFile_Throttle` (2 MB at limit 1 MB/s takes ≥ 1.5 s), `TestHash_MatchesSHA256`.
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(peerapi): resumable verified file streaming`.

### Task 9: Transfer engine (puller)

**Files:** Create `internal/transfer/puller.go`; Test `internal/transfer/puller_test.go`

**Interfaces:**
- Consumes: Task 8 client methods, Task 7 fsops.
- Produces:
  - `type Event struct { Kind string; Path string; BytesDone, BytesTotal int64; FilesDone, FilesTotal int; RateBps int64; Err string }` — Kind ∈ `file_start|file_done|file_skip|file_error|file_locked|progress` (progress at most once per second).
  - `type Source interface { List(ctx, path string, o fsops.ListOptions) ([]fsops.Entry, error); Stat(ctx, path string) (fsops.Entry, error); OpenFile(ctx, path string, offset, limitBps int64) (*peerapi.FileStream, error); Hash(ctx, path string) (string, int64, time.Time, error) }` — `*peerapi.Client` satisfies it.
  - `type Puller struct { Src Source; LimitBps int64; Parallel int; Checksum bool; Events func(Event); RetryWindow time.Duration; Backoff func(attempt int) time.Duration }` (defaults: Parallel 4, RetryWindow 15m, Backoff 1s doubling capped 30s).
  - `func (p *Puller) PullFile(ctx, src, dst string) (FileResult, error)`; `FileResult{ Status string /* copied|skipped */; Bytes int64 }`.
  - `func (p *Puller) PullTree(ctx, src, dst string, o fsops.ListOptions) (Summary, error)`; `Summary{ Copied, Skipped int; Bytes int64; Failed []FileError; Locked []string }`, `FileError{Path, Err string}`. Returns `ErrPartial` when Failed or Locked is non-empty; returns an `IsUnreachable` error if the source stayed unreachable past RetryWindow.

Per-file algorithm (decided here, not by the signatures):
1. If `dst` exists and is identical (size+mtime, or SHA-256 via `Src.Hash` when Checksum) → skip.
2. `part = dst+".rcpart"`, `meta = part+".json"` holding source `{size, mtime}`. If meta disagrees with current `Src.Stat` → delete part and meta. Offset = size of part.
3. Stream from offset, appending; when offset = 0 hash while writing and compare with the trailer; otherwise hash the whole part afterwards and compare with `Src.Hash`.
4. Trailer `changed` → discard part, retry after the rest of the tree; still changing at the end → `Locked`.
5. Hash mismatch → delete part, retry; 3 failed verifications → `FileError`.
6. Connection error → keep part, sleep Backoff, resume; give up after RetryWindow with no progress.
7. Success → `os.Chtimes(part, mtime)`, rename part → dst (replace), delete meta.
`PullTree` creates the directory structure first, then runs a worker pool of `Parallel`.

- [ ] **Step 1: Write failing tests** (use a peertest group; fault injection via an `http.Handler` wrapper in the test that cuts the connection after N bytes or flips a byte):
  `TestPullFile_Verified`, `TestPullFile_ResumeAfterCut` (cut at 40%; assert bytes requested on the second attempt start at the part size),
  `TestPullFile_CorruptByteRetriedThenOK`, `TestPullFile_AlwaysCorruptFailsAfter3` (no dst file left, no `.rcpart`),
  `TestPullFile_SourceChangedDuringRead` (ends in Locked, dst absent),
  `TestPullTree_ConnectionDrops` (20 files, cut every 3rd request; all copied, all hashes match),
  `TestPullTree_SkipsIdentical` (second run: Copied 0, Skipped 20, zero file requests),
  `TestPullTree_UnicodeAndLongPaths` (`M42 Ориона/свет 001.fits` and a 300-char path),
  `TestPullTree_PreservesMtime`, `TestPullTree_UnreachableGivesUp` (server stopped, RetryWindow 2s → IsUnreachable).
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(transfer): resumable verified puller`.

### Task 10: Audit log

**Files:** Create `internal/audit/audit.go`; Modify `internal/peerapi/server.go` (log in `Member` wrapper); Test `internal/audit/audit_test.go`

**Interfaces:**
- Produces:
  - `type Event struct { Time time.Time; Peer, PeerFP, Action string; Args map[string]any; Result string }` (JSON snake_case).
  - `audit.Open(path string, maxBytes int64, keep int) (*Log, error)` (service uses 10 MB, 5); `(*Log) Write(e Event)`; `(*Log) Read(since time.Time) ([]Event, error)` across `audit.log`, `audit.1.log` … `audit.4.log`, oldest first.
  - `Server.Audit *audit.Log`; `Member` logs Action = route pattern, Args = query params + JSON body fields (file content never logged), Result = HTTP status.
  - Route `GET /v1/audit?since=` + client `Audit(ctx, since time.Time) ([]audit.Event, error)`.

- [ ] **Step 1: Write failing tests:** `TestRotate_KeepsFive` (maxBytes 1 KB, write 50 events → exactly 5 files, newest event present), `TestRead_Since`, `TestPeerRequestIsAudited` (peertest list request appears with peer name and path).
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(audit): rotated JSON-lines audit log`.

### Task 11: Job manager

**Files:** Create `internal/jobs/jobs.go`; Test `internal/jobs/jobs_test.go`

**Interfaces:**
- Produces:
  - `type PullSpec struct { SourceMachine, SourcePath, DestPath, Glob, Newer string; Recursive, Checksum bool; LimitBps int64; Parallel int }`
  - `type ExecSpec struct { Argv []string; Cwd, Timeout, As string }`
  - `type Spec struct { Kind string /* pull|exec */; Pull *PullSpec; Exec *ExecSpec }`
  - `type Job struct { ID, Machine string; Spec Spec; State string; RequestedBy string; Created, Started, Finished time.Time; ExitCode *int; Error string; Summary json.RawMessage }` — State ∈ `queued|running|done|failed|cancelled|interrupted`; reference printed to users as `machine/id` (ID = 8 hex chars).
  - `type Runner interface { Run(ctx context.Context, j *Job, out *Output) (exitCode int, summary any, err error) }`
  - `type Output` with `Stdout() io.Writer`, `Stderr() io.Writer`, `Event(v any)` — appends JSON lines `{"t","stream":"stdout|stderr|event","data"|"event"}` to `<dir>/<id>/output.jsonl`.
  - `jobs.NewManager(dir, machine string, runners map[string]Runner, now func() time.Time) (*Manager, error)`; methods `Submit(spec Spec, by string) (*Job, error)`, `Get(id) (*Job, error)`, `List() []*Job`, `Cancel(id) error`, `Wait(ctx, id) (*Job, error)`, `OpenOutput(id string, follow bool) (io.ReadCloser, error)` (follow ends when the job finishes), `Resume() error` (pull jobs queued/running → re-run; exec running → `interrupted`), `Prune() int` (delete finished jobs older than 7 days; service calls it hourly).
  - Job state written to `<dir>/<id>/job.json` atomically (write temp + rename) on every transition.

- [ ] **Step 1: Write failing tests** with a fake runner: `TestSubmitRunsAndFinishes`, `TestCancelStopsRunner` (ctx cancelled, State cancelled), `TestFollowOutputStreamsUntilDone`, `TestResume_PullRequeued_ExecInterrupted` (write job.json files by hand, new Manager, Resume), `TestPrune_SevenDays` (fake clock), `TestWait_ReturnsExitCode`.
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(jobs): persistent job manager`.

### Task 12: Pull and exec runners, jobs over the peer API

**Files:** Create `internal/runners/runners.go`, `internal/peerapi/jobs.go`; Test `internal/runners/runners_test.go`, `internal/peerapi/jobs_test.go`

**Interfaces:**
- Consumes: Tasks 9, 11; `peers.Registry` (Task 6).
- Produces:
  - `type PullRunner struct { Dial func(machine string) (transfer.Source, error) }` — builds a `transfer.Puller` from the spec (Parallel default 4); `Events` → `out.Event`; summary = `transfer.Summary`; exit code 0, 4 on `ErrPartial`, 3 on unreachable.
  - `type ExecRunner struct{}` — `exec.CommandContext` with Argv, Cwd, Timeout (`time.ParseDuration`, empty = none); streams stdout/stderr to Output; exit code = process exit code. In this plan `As` is accepted but both values run as the node's own account (Plan 2 routes `user` through the session agent and kills the process tree).
  - Peer routes (member only): `POST /v1/jobs` (body Spec → Job), `GET /v1/jobs`, `GET /v1/jobs/{id}`, `POST /v1/jobs/{id}/cancel`, `GET /v1/jobs/{id}/wait` (blocks until finished or client disconnect), `GET /v1/jobs/{id}/output?follow=1` (streamed, flushed per line).
  - Client: `SubmitJob(ctx, Spec) (*jobs.Job, error)`, `Jobs(ctx)`, `Job(ctx, id)`, `CancelJob`, `WaitJob(ctx, id) (*jobs.Job, error)`, `JobOutput(ctx, id string, follow bool) (io.ReadCloser, error)`.

- [ ] **Step 1: Write failing tests:** `TestExecRunner_ExitCodeAndOutput` (Windows: `cmd /c "echo hi & exit 3"` → code 3, stdout `hi`), `TestExecRunner_Timeout`, `TestPullJob_OverPeerAPI` (group A,B: submit a pull job on B with source A, wait, files present), `TestJobOutput_FollowOverHTTP2`, `TestDisconnectDoesNotCancel` (cancel the client ctx during follow; job still finishes `done`).
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat: pull and exec jobs over the peer API`.

### Task 13: Pairing, promote and revocation over the network

**Files:** Create `internal/peerapi/trustapi.go`; Test `internal/peerapi/trustapi_test.go`

**Interfaces:**
- Consumes: Tasks 3, 4, 5.
- Produces:
  - `Server.Pairing *pairing.Window`.
  - `POST /v1/pair/join` (**not** member-gated; the TLS client cert may be self-signed): body `{"name","proof"}` where proof = `JoinerProof(code, joinerFP, hostFP)`, joinerFP taken from the request's TLS peer cert, hostFP from the server's own key. On success: `{"member_cert","ca_cert","revocations","host_proof"}` and the host registers the joiner as a peer. Wrong code → 403 `forbidden`.
  - `func peerapi.Join(ctx, st *trust.State, addr, name, code string) (host peers.Peer, err error)` — dials with a TLS config that accepts any server cert, records the server's fingerprint, sends the proof, **verifies `host_proof` before calling `st.AcceptMembership`**.
  - `POST /v1/trust/promote {"ca_key"}` (member only) → `st.AcceptCAKey`.
  - `GET /v1/trust/revocations` and `POST /v1/trust/revocations` (member only; `ApplyRevocations`). `func peerapi.Gossip(ctx, st, peers []peers.Peer)` pushes the current list to every peer (best effort). Nodes compare `Info.RevocationVersion` on contact and pull the newer list.

- [ ] **Step 1: Write failing tests:** `TestJoin_EndToEnd` (outsider joins holder with the code; then member-only `Info` works both ways), `TestJoin_WrongCodeThreeTimesClosesWindow`, `TestJoin_RelayDetected` (a TLS relay with its own cert in between → join fails on both sides), `TestJoin_HostWithoutCAKeyRefuses`, `TestPromote_ThenPromotedCanAdmit`, `TestRevoke_GossipLocksOut` (holder revokes C, gossips; B rejects C; C cannot rejoin by re-signing because it never had the CA key).
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat: network pairing, promote, revocation gossip`.

### Task 14: Discovery

**Files:** Create `internal/discovery/discovery.go`; Test `internal/discovery/discovery_test.go`

**Interfaces:**
- Produces:
  - `type Beacon struct { Kind string /* announce|query */; Name, Fingerprint, Version string; Port int; Time time.Time; Cert []byte }` and `type Packet struct { Beacon Beacon; Sig []byte }` (JSON, < 1400 bytes).
  - `func Sign(b Beacon, key ed25519.PrivateKey) Packet`; `func Verify(p Packet, caCert *x509.Certificate, revoked map[string]bool, now time.Time) (Beacon, error)` — `ErrBadSig`, `ErrNotMember` (cert not from group CA; caller shows it as "unpaired RigControl found"), `ErrStale` (|now − Time| > 5 min).
  - `type Options struct { Port int; Interval time.Duration /* 30s */; Targets []string /* default: 255.255.255.255 + each interface's directed broadcast */; Self func() Packet; OnBeacon func(b Beacon, from net.IP, member bool) }`; `func Run(ctx, o Options) error` — announces every Interval, answers `query` immediately; `func Query(ctx, o Options, wait time.Duration)` sends one query.

- [ ] **Step 1: Write failing tests:** `TestVerify_Member`, `TestVerify_Outsider` (ErrNotMember), `TestVerify_Tampered` (ErrBadSig), `TestVerify_Stale`, `TestRun_LoopbackQueryAnswered` (two Runs on different ports, Targets `127.0.0.1:<port>`; Query yields the other's Beacon within 1 s).
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(discovery): signed LAN beacons`.

### Task 15: Local API, service wiring, test environment

**Files:** Create `internal/localapi/localapi.go`, `internal/localapi/listen_windows.go`, `internal/localapi/listen_other.go`, `internal/service/service.go`, `internal/testenv/testenv.go`, `internal/cli/service.go`; Test `internal/service/service_test.go`

**Interfaces:**
- Consumes: everything above.
- Produces:
  - `localapi.Listen(cfg config.Config) (net.Listener, error)` — Windows: `winio.ListenPipe(cfg.Pipe, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;BA)" + one (A;;GA;;;<sid>) per cfg.AllowedSIDs})`; if AllowedSIDs is empty, the current user's SID is added. Other OS: unix socket `<DataDir>/rc.sock`, mode 0600.
  - `localapi.Dial(cfg config.Config) *http.Client` (HTTP/1.1 over pipe/socket, base URL `http://local`).
  - Local routes: `GET /local/self` (Info + group status), `GET /local/machines` (registry merged with discovery, each probed with `Info` with a 2 s timeout → `{name, alias, fingerprint, addr, online, version, last_seen, member}`), `POST /local/peers/add {"addr"}` (probe Info, register), `POST /local/peers/rename {"name","alias"}`, `POST /local/group/create {"name","force"}`, `POST /local/group/pair-code` → `{"code","expires"}`, `POST /local/group/join {"addr","code"}`, `POST /local/group/promote {"machine"}`, `POST /local/group/revoke {"machine"}` (revoke + gossip), `POST /local/group/rekey`.
  - `ANY /m/{machine}/v1/...` → if machine is this node: served by the peer mux in-process with Peer `{Name: "local:"+username}`; otherwise `httputil.ReverseProxy` to the peer with `ClientTLSConfig`, `FlushInterval: -1`. Unknown machine → 404 `unknown_machine`; dial failure → 502 `unreachable`.
  - `PullRunner.Dial` resolves through the registry; this node's own name dials `127.0.0.1:<port>`.
  - `service.Start(ctx, cfg config.Config) (*Service, error)`; `(*Service) Addr() string`, `Stop() error`. Starts peer listener (wrapped by netguard), discovery (unless `cfg.DiscoveryPort == 0`), job manager `Resume` + hourly `Prune`, audit at `<DataDir>/audit.log`.
  - CLI `rc service run` (foreground, Ctrl+C stops).
  - `testenv.StartNode(t, name string) *Node` (temp DataDir, Port 0, DiscoveryPort 0, unique pipe `\\.\pipe\rc-test-<random>`); `(*Node) RC(args ...string) (stdout, stderr string, code int)` runs `cli.Execute` with `--pipe` and `--data-dir`; `testenv.Group(t, names ...string) []*Node` creates the group on the first node and joins the rest through the CLI (`group pair` → `group join`).

- [ ] **Step 1: Write failing tests:** `TestService_StartStop`, `TestLocalProxy_SelfAndPeer` (via `localapi.Dial`: `/m/<self>/v1/info` and `/m/<peer>/v1/info` both succeed), `TestLocalProxy_UnknownMachine`, `TestJobsResumeAfterRestart` (start a slow pull, Stop, Start again, job completes).
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat: local API, service wiring, test env`.

### Task 16: CLI — group, machines, disks, file commands

**Files:** Create `internal/cli/render.go`, `internal/cli/group.go`, `internal/cli/machines.go`, `internal/cli/fs.go`; Test `internal/cli/cli_e2e_test.go`

**Interfaces:**
- Consumes: Task 15 local API, Task 6 `rpath.Parse`.
- Produces:
  - `render.Table(w io.Writer, headers []string, rows [][]string)`, `render.JSON(w io.Writer, v any)`; sizes human-readable in tables (`312 GB`), raw bytes in JSON.
  - `type exitError struct{ code int; msg string }`; mapping: cobra usage error → 2, local API `unreachable` → 3, `ErrPartial` → 4, other → 1. Error text goes to stderr; with `--json` stderr gets `{"error":{"code","message"}}`.
  - Commands: `rc group create [name] [--force]`, `rc group pair` (prints code and expiry), `rc group join <host[:port]> <code>`, `rc group promote <machine>`, `rc group revoke <machine> --yes`, `rc group rekey --yes`, `rc group status`; `rc machines`, `rc add <ip-or-host[:port]>`, `rc rename <machine> <alias>`; `rc disks [machine]` (no machine = all online machines), `rc ls <m:path> [--glob] [--newer 18h] [-r]`, `rc stat`, `rc mkdir`, `rc mv <m:src> <m:dst>` (same machine only, else usage error), `rc rm <m:path> [-r] --yes` (without `--yes` → exit 2 and nothing deleted).
  - JSON shapes: `machines` → `[{name,alias,fingerprint,addr,online,version,last_seen,member}]`; `disks` → `[{machine,root,label,type,fs,free,total,transferable}]`; `ls` → `[{name,path,size,mtime,is_dir}]`.

- [ ] **Step 1: Write failing tests** using `testenv.Group(t, "rig", "work")`: `TestCLI_GroupAndMachines` (`machines --json` lists both online), `TestCLI_DisksAllMachines`, `TestCLI_LsFilters`, `TestCLI_RmRequiresYes` (exit 2, file still there), `TestCLI_UnknownMachineExit` (exit 1, message names the machine), `TestCLI_OfflineMachineExit3` (stop node, `ls` → exit 3), `TestCLI_JSONErrorShape`.
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(cli): group, machines, disks and file commands`.

### Task 17: CLI — transfers, exec, jobs

**Files:** Create `internal/cli/transfer.go`, `internal/cli/jobs.go`, `internal/cli/exec.go`, `internal/cli/log.go`; Test `internal/cli/transfer_e2e_test.go`

**Interfaces:**
- Consumes: Tasks 12, 15, 16.
- Produces:
  - `rc pull <m:src> <local-dst>`, `rc push <local-src> <m:dst>`, `rc cp <a:src> <b:dst>` — each submits a pull job **on the destination machine** with the source machine set (push: source = this node; local relative paths are made absolute before sending). Flags: `--glob`, `--newer`, `-r` (implied when the source is a directory), `--checksum`, `--limit 50MB/s` (parse `KB/MB/GB` per second → bytes/s), `--parallel N`, `--detach`.
  - `rc exec <machine> [--as user|system] [--cwd] [--timeout] [--detach] -- cmd args...` (default `--as user`).
  - Following: print the job ref, then follow output. Tables mode: a single updating progress line (files, bytes, rate, ETA) and stdout/stderr passthrough for exec; `--json`: JSON-lines events, then a final `{"job": <Job>}` line. Ctrl+C prints `detached: <machine/id> still running — rc wait <machine/id>` and exits 0 without cancelling.
  - `rc jobs [machine]`, `rc wait <machine/id>` (exit code from the job: exec → remote code, pull → 0/3/4), `rc output <machine/id> [--follow]`, `rc cancel <machine/id>`, `rc log [machine] [--since 24h]`.

- [ ] **Step 1: Write failing tests** (testenv group `rig`, `work`, `nas`; source tree of 30 files with a sub-folder on rig):
  `TestE2E_PullFolder` (all files at destination, hashes equal, exit 0),
  `TestE2E_PushAndCpDirect` (`cp rig:… nas:…` run from work: the audit log on rig shows the file reads came from `nas`, not `work`),
  `TestE2E_DetachAndWait` (run `pull` with a context that is cancelled after the first event, simulating Ctrl+C; exit 0 with the "detached" line; `rc wait` → exit 0 and files complete),
  `TestE2E_PartialExit4` (one source file held locked → exit 4, JSON summary lists it under `locked`),
  `TestE2E_ExecExitCode` (`exec rig -- cmd /c exit 5` → exit 5),
  `TestE2E_ExecDetachOutput` (`--detach`, then `output --follow` shows the text),
  `TestE2E_LogShowsCommands`.
- [ ] **Step 2–4:** run (FAIL) → implement → run (PASS).
- [ ] **Step 5: Commit** `feat(cli): transfers, exec and jobs`.

### Task 18: Portability check and README

**Files:** Create `README.md`, `internal/portability_test.go`

**Interfaces:** none new.

- [ ] **Step 1: Write failing test** `TestLinuxBuild` — runs `go build ./...` with `GOOS=linux GOARCH=amd64` (and `GOARCH=arm64`) via `os/exec`; skipped with `-short`.
- [ ] **Step 2: Run** → it fails if any Windows-only call leaked out of a `_windows.go` file; fix by moving code behind the existing interfaces.
- [ ] **Step 3: Write README:** what RigControl is; building (`go build -o rc.exe ./cmd/rc`); first-time setup for this stage (run `rc service run` in an admin console on each PC, `rc group create` on the main PC, `rc group pair` + `rc group join` on others); the main commands with the "fetch last night's frames" example; exit codes; the Windows Defender/SmartScreen note (unsigned remote-control tools are often flagged, add an exclusion for the folder); security model in five lines; what Plans 2 and 3 add.
- [ ] **Step 4: Run** `go vet ./...` and `go test ./...` → PASS.
- [ ] **Step 5: Commit** `docs: README; test: linux cross-compile`.
