// Package localapi is the node's control API for the local CLI: HTTP/1.1
// over a named pipe (Unix socket elsewhere). It serves /local/* routes and
// relays /m/{machine}/v1/... to the peer API of the named machine (this node
// in-process, others through mutual TLS pinned to their fingerprint).
package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/discovery"
	"rigcontrol/internal/identity"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/trust"
)

// Error codes of the local API beyond peerapi's.
const (
	CodeUnknownMachine = "unknown_machine"
	CodeUnreachable    = "unreachable"
	CodeWrongMachine   = "wrong_machine"
	// CodeNotApproved: confirm before the other PC allowed the join.
	CodeNotApproved = "not_approved"
	// CodeNotWaiting: Allow on a request that was already allowed.
	CodeNotWaiting = "not_waiting"
	// CodeAlreadyInGroup: joining another group from a PC in a group,
	// without force.
	CodeAlreadyInGroup = "already_in_group"
	// CodeJoinInProgress: Allow while this PC is itself asking to join.
	CodeJoinInProgress = "join_in_progress"
	// CodeAmbiguous: a name matches several PCs or join requests.
	CodeAmbiguous = "ambiguous"
)

// logf reports background problems (stderr).
var logf = log.Printf

// probeTimeout bounds each Info probe made for /local/machines.
const probeTimeout = 2 * time.Second

// Options wires the API to the node.
type Options struct {
	Name   string          // this node's machine name
	Trust  *trust.State    // this node's trust state
	Peers  *peers.Registry // known machines
	Server *peerapi.Server // this node's peer API, served in-process for /m/<Name>
	Pool   *Pool           // per-machine clients
	Audit  *audit.Log      // records /local/* changes (nil: none)
	Addr   string          // this node's peer API listen address
	// Addrs, when non-nil, returns the addresses other PCs reach this node
	// at (host:port); /local/self reports them instead of a wildcard Addr.
	Addrs func() []string
	// DefaultPort is used for addresses given without a port.
	DefaultPort int
	// FirewallOK, when non-nil, reports whether this PC's firewall rules for
	// RigControl are in place; /local/self passes it on (checked at most
	// once a minute) so the viewer can say why no other PC shows up.
	FirewallOK func() bool
	// Query, when non-nil, runs an active discovery query for /local/machines.
	Query func(ctx context.Context) []discovery.Found
	// OnTrustChange is called after the group CA changes (create, join,
	// rekey), e.g. to restart discovery with the new CA.
	OnTrustChange func()
}

// API serves the local control routes.
type API struct {
	o   Options
	mux *http.ServeMux
	srv *http.Server

	ctx    context.Context // background work; cancelled by Close
	cancel context.CancelFunc

	mu       sync.Mutex
	wg       sync.WaitGroup
	closed   bool
	fresh    map[net.Conn]bool    // accepted connections that never sent a request
	seen     map[string]sighting  // discovery beacons by fingerprint
	verified map[string]time.Time // last beacon verification probe by fingerprint
	syncing  map[string]bool      // revocation sync in flight by fingerprint
	joins    map[string]*joinWait // joins this PC is making, by request id
	joining  int                  // /local/pair/join requests in progress

	now  func() time.Time // the clock (tests replace it)
	fwAt time.Time        // when FirewallOK was last asked
	fwOK bool             // its answer
}

// New returns the API; call Serve to accept connections.
func New(o Options) *API {
	ctx, cancel := context.WithCancel(context.Background())
	a := &API{
		o: o, mux: http.NewServeMux(), ctx: ctx, cancel: cancel, now: time.Now,
		fresh: map[net.Conn]bool{}, seen: map[string]sighting{}, verified: map[string]time.Time{}, syncing: map[string]bool{},
		joins: map[string]*joinWait{},
	}
	a.mux.HandleFunc("GET /local/self", a.handleSelf)
	a.mux.HandleFunc("GET /local/machines", a.handleMachines)
	a.mux.HandleFunc("GET /local/resolve", a.handleResolve)
	a.mux.Handle("POST /local/peers/add", a.audited(a.handlePeersAdd))
	a.mux.Handle("POST /local/peers/rename", a.audited(a.handlePeersRename))
	a.mux.Handle("POST /local/peers/forget", a.audited(a.handlePeersForget))
	a.registerGroup()
	a.registerPair()
	a.mux.HandleFunc("/m/{machine}/{rest...}", a.handleMachine)
	a.srv = &http.Server{
		Handler:           a.mux,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, callerKey{}, callerName(c))
		},
		ConnState: a.trackConn,
	}
	// Shutdown waits for connections that never sent a request (a client
	// transport may dial a spare one) as if they were busy; close them as soon
	// as shutdown has closed the listener.
	a.srv.RegisterOnShutdown(a.closeFresh)
	return a
}

// Handler returns the route handler (for tests; Serve uses it).
func (a *API) Handler() http.Handler { return a.mux }

// Serve accepts control connections on ln until Close.
func (a *API) Serve(ln net.Listener) error {
	err := a.srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Close stops serving (open requests get up to two seconds), cancels
// background probes and waits for them.
func (a *API) Close() {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	a.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.srv.Shutdown(ctx); err != nil {
		a.srv.Close()
	}
	a.wg.Wait()
}

func (a *API) trackConn(c net.Conn, s http.ConnState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s == http.StateNew {
		a.fresh[c] = true
	} else {
		delete(a.fresh, c)
	}
}

func (a *API) closeFresh() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for c := range a.fresh {
		c.Close()
		delete(a.fresh, c)
	}
}

// goBG runs f in the background unless the API is closing.
func (a *API) goBG(f func(ctx context.Context)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		f(a.ctx)
	}()
}

type callerKey struct{}

// caller names the local user making the request: "local:<account>".
func caller(r *http.Request) string {
	name, _ := r.Context().Value(callerKey{}).(string)
	if name == "" {
		name = "unknown"
	}
	return "local:" + name
}

// selfInfo is this node's Info with the live revocation state.
func (a *API) selfInfo() peerapi.Info {
	info := a.o.Server.Self
	rl := a.o.Trust.Revocations()
	info.RevocationVersion, info.RevocationDigest = rl.Version, rl.Digest()
	return info
}

type groupStatus struct {
	Member            bool   `json:"member"`
	Name              string `json:"name"`
	CAHolder          bool   `json:"ca_holder"`
	RevocationVersion int    `json:"revocation_version"`
	Revoked           int    `json:"revoked"`
}

type selfResp struct {
	peerapi.Info
	ExeSHA256 string      `json:"exe_sha256"` // hex SHA-256 of the running exe
	Addr      string      `json:"addr"`       // the first of Addrs, else the listen address
	Addrs     []string    `json:"addrs"`      // where other PCs can reach this node
	Group     groupStatus `json:"group"`      // group.member: whether this PC is in a group
	// PairPausedUntil is set while join requests to this PC are paused
	// (several were dropped half-way, as a relay would).
	PairPausedUntil *time.Time `json:"pair_paused_until,omitempty"`
	// FirewallOK says whether RigControl's firewall rules are in place;
	// absent when not checked (not the installed service).
	FirewallOK *bool `json:"firewall_ok,omitempty"`
}

// firewallEvery is how long a firewall check's answer is reused.
const firewallEvery = time.Minute

// firewallOK asks Options.FirewallOK, at most once per firewallEvery (it
// runs netsh); nil when there is no check.
func (a *API) firewallOK() *bool {
	if a.o.FirewallOK == nil {
		return nil
	}
	a.mu.Lock()
	now := a.now()
	ok, fresh := a.fwOK, !a.fwAt.IsZero() && now.Sub(a.fwAt) < firewallEvery
	a.mu.Unlock()
	if !fresh {
		ok = a.o.FirewallOK() // outside the lock: netsh takes a while
		a.mu.Lock()
		a.fwOK, a.fwAt = ok, now
		a.mu.Unlock()
	}
	return &ok
}

// selfAddrs returns where other PCs can reach this node, best first, and the
// single address to show when one is wanted.
func (a *API) selfAddrs() (string, []string) {
	var addrs []string
	if a.o.Addrs != nil {
		addrs = a.o.Addrs()
	}
	if addrs == nil {
		addrs = []string{}
	}
	if len(addrs) > 0 {
		return addrs[0], addrs
	}
	return a.o.Addr, addrs
}

func (a *API) self() selfResp {
	st := a.o.Trust
	rl := st.Revocations()
	g := groupStatus{Member: st.IsMember(), CAHolder: st.IsCAHolder(), RevocationVersion: rl.Version, Revoked: len(rl.Fingerprints)}
	if ca := st.CACert(); ca != nil {
		g.Name = ca.Subject.CommonName
	}
	addr, addrs := a.selfAddrs()
	out := selfResp{Info: a.selfInfo(), ExeSHA256: a.o.Server.ExeSHA256(), Addr: addr, Addrs: addrs, Group: g}
	if t := a.pairPausedUntil(); !t.IsZero() {
		out.PairPausedUntil = &t
	}
	out.FirewallOK = a.firewallOK()
	return out
}

func (a *API) handleSelf(w http.ResponseWriter, r *http.Request) {
	peerapi.WriteJSON(w, http.StatusOK, a.self())
}

// Resolved is a machine name or alias resolved by /local/resolve.
type Resolved struct {
	Name        string `json:"name"`        // the canonical (registry) name
	Fingerprint string `json:"fingerprint"` // "" when none is known
	Self        bool   `json:"self"`
}

// handleResolve resolves ?machine= (a name or alias) to the machine's
// canonical name and fingerprint, so a request that runs on another machine
// can name it unambiguously.
func (a *API) handleResolve(w http.ResponseWriter, r *http.Request) {
	machine := r.URL.Query().Get("machine")
	if a.isSelf(machine) {
		peerapi.WriteJSON(w, http.StatusOK, Resolved{Name: a.o.Name, Fingerprint: a.o.Trust.Fingerprint(), Self: true})
		return
	}
	p, err := a.o.Peers.Resolve(machine)
	if err != nil {
		peerapi.WriteError(w, http.StatusNotFound, CodeUnknownMachine, "unknown machine: "+machine)
		return
	}
	peerapi.WriteJSON(w, http.StatusOK, Resolved{Name: p.Name, Fingerprint: p.Fingerprint})
}

// isSelf reports whether machine names this node.
func (a *API) isSelf(machine string) bool {
	if strings.EqualFold(machine, a.o.Name) {
		return true
	}
	cn := a.o.Trust.Identity().Cert.Subject.CommonName
	return cn != "" && strings.EqualFold(machine, cn)
}

// withPort appends DefaultPort to an address given without one.
func (a *API) withPort(addr string) string {
	addr = strings.TrimSpace(addr)
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	port := a.o.DefaultPort
	if port == 0 {
		port = 47800
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), strconv.Itoa(port))
}

// writePeerError answers with the local API's view of a failed call to
// machine: a peer's own error passes through; connection problems are 502.
func writePeerError(w http.ResponseWriter, machine string, err error) {
	var pe *peerapi.Error
	switch {
	case errors.As(err, &pe):
		peerapi.WriteError(w, pe.Status, pe.Code, pe.Message)
	case errors.Is(err, peerapi.ErrWrongMachine):
		peerapi.WriteError(w, http.StatusBadGateway, CodeWrongMachine,
			"the server at "+machine+"'s address is a different machine (reinstalled, or the address was reused): "+err.Error())
	case errors.Is(err, identity.ErrRevoked):
		peerapi.WriteError(w, http.StatusBadGateway, peerapi.CodeRevoked, machine+" has been revoked from the group")
	case errors.Is(err, identity.ErrNotMember):
		peerapi.WriteError(w, http.StatusBadGateway, peerapi.CodeNotMember, machine+" is not a member of this group: "+err.Error())
	default:
		peerapi.WriteError(w, http.StatusBadGateway, CodeUnreachable, machine+" is unreachable: "+err.Error())
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// statusRecorder captures the response status for the audit log.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush (streamed replies).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

type auditNotesKey struct{}

// auditNote adds k=v to the audit event of the /local request being served
// (no-op when it is not audited). Never pass secrets.
func auditNote(r *http.Request, k string, v any) {
	if m, ok := r.Context().Value(auditNotesKey{}).(map[string]any); ok {
		m[k] = v
	}
}

// audited records a /local/* change (caller, JSON arguments without secrets,
// the {id} path value, notes added with auditNote, status) in the node's
// audit log.
func (a *API) audited(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.o.Audit == nil {
			h(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		r.Body = io.NopCloser(bytes.NewReader(body))
		var args map[string]any
		if json.Unmarshal(body, &args) == nil {
			for k := range args {
				if k == "code" {
					args[k] = "[redacted]"
				}
			}
		}
		notes := map[string]any{}
		r = r.WithContext(context.WithValue(r.Context(), auditNotesKey{}, notes))
		sw := &statusRecorder{ResponseWriter: w}
		h(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		if id := r.PathValue("id"); id != "" {
			notes["id"] = id
		}
		if len(notes) > 0 && args == nil {
			args = map[string]any{}
		}
		for k, v := range notes {
			args[k] = v
		}
		a.o.Audit.Write(audit.Event{
			Time: time.Now().UTC(), Peer: caller(r), Action: r.Pattern,
			Args: args, Result: strconv.Itoa(sw.status),
		})
	})
}
