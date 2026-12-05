// Package peerapi is the HTTP/2 mutual-TLS API machines use to talk to each other.
package peerapi

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"net/http"
	"runtime"
	"sync"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/identity"
	"rigcontrol/internal/jobs"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/power"
	"rigcontrol/internal/session"
	"rigcontrol/internal/sysinfo"
	"rigcontrol/internal/trust"
)

// Version is the node version reported to peers; set with -ldflags.
var Version = "dev"

// Info describes a node.
type Info struct {
	Name              string `json:"name"`
	Fingerprint       string `json:"fingerprint"`
	Version           string `json:"version"`
	OS                string `json:"os"`
	RevocationVersion int    `json:"revocation_version"`
	// RevocationDigest is trust.RevocationList.Digest of the live list.
	RevocationDigest string `json:"revocation_digest"`
}

// Peer identifies the authenticated caller of a member route.
type Peer struct {
	Name string
	FP   string
}

type peerKey struct{}

// PeerFrom returns the caller recorded by Member.
func PeerFrom(ctx context.Context) Peer {
	p, _ := ctx.Value(peerKey{}).(Peer)
	return p
}

// Server is the peer API router.
type Server struct {
	Trust *trust.State
	Self  Info
	Mux   *http.ServeMux
	// Transfer tunes file sending; the zero value is unlimited with normal I/O
	// priority. Set it before serving.
	Transfer config.TransferConfig
	// Audit, when non-nil, records every member request.
	Audit *audit.Log
	// Jobs runs submitted jobs; nil makes the job routes answer 503.
	Jobs *jobs.Manager
	// System answers sysinfo, ps and kill; nil makes those routes answer 503.
	System sysinfo.System
	// Desktop answers screenshot and input; nil makes those routes answer 503.
	Desktop desktop.Desktop
	// Live answers the live screen, input and clipboard routes; nil makes them
	// answer 503.
	Live desktop.Live
	// SAS sends Ctrl+Alt+Del (service mode only); nil makes POST /v1/sas
	// answer 503 not_service.
	SAS func() error
	// Launcher starts programs as the logged-in user (service mode); nil
	// starts them detached as the node's own account.
	Launcher session.Launcher
	// Power reboots, shuts down and logs off; nil makes POST /v1/power
	// answer 503. Tests inject a fake: nothing else may call the real one.
	Power power.Power
	// HasUserSession reports whether anybody is logged in at the console
	// (logoff is refused when not); nil asks the session package.
	HasUserSession func() bool
	// LogoffDelay is the wait before a requested log off runs; 0 means
	// power.Delay. Reboot and shutdown pass power.Delay to the OS instead.
	LogoffDelay time.Duration
	// Update stages a pushed rc.exe (POST /v1/update); nil makes the route
	// answer 503. Tests inject a fake or a Stager that never launches.
	Update Updater
	// ExeSHA, when non-nil, replaces update.OwnSHA as the hex SHA-256 of the
	// running exe reported by GET /v1/version (tests).
	ExeSHA func() string
	// Logf receives background failures that no client can see; nil uses
	// the standard logger.
	Logf func(format string, args ...any)
	// Pairing is the one-time pairing window (codes are made with
	// Pairing.Open); nil means no code can be open. Set it before serving.
	Pairing *pairing.Window
	// Peers, when non-nil, receives every machine admitted through pairing.
	// Set it before serving.
	Peers *peers.Registry
	// OnPaired, when non-nil, is called after a machine joined through this
	// node, with the address it says it listens on (its connection's IP and
	// the port it sent), before the reply is sent; it must not block. The
	// address is unproven. Set it before serving.
	OnPaired func(name, fp, addr string)
	// PairRequests holds the join requests waiting for the owner (spec 7.2);
	// NewServer sets one on the real clock. Set it before serving.
	PairRequests *pairing.Requests
	// SourceAllowed, when non-nil, replaces netguard.Allowed(ip, nil) as the
	// LAN-only check of join requests (the listener applies it too). Set it
	// before serving.
	SourceAllowed func(net.IP) bool
	// CAHolderName, when non-nil, names a PC of this group that holds the CA
	// key, for join requests sent to a member that does not. Set it before
	// serving.
	CAHolderName func() string
	// OnGroupCreated, when non-nil, is called after a join confirmed on a
	// machine in no group made it create its group. Set it before serving.
	OnGroupCreated func()

	allowMu sync.Mutex    // serialises Allow (it may create the group)
	endOnce sync.Once     // closes ending
	ending  chan struct{} // closed by EndStreams

	pairMu    sync.Mutex
	pairNames map[string]string // pairing session -> requested machine name
}

// NewServer returns a server with the built-in routes registered. Self.OS and
// Self.Version default to the running values.
func NewServer(st *trust.State, self Info) *Server {
	if self.OS == "" {
		self.OS = runtime.GOOS
	}
	if self.Version == "" {
		self.Version = Version
	}
	s := &Server{Trust: st, Self: self, Mux: http.NewServeMux(), PairRequests: pairing.NewRequests(time.Now), ending: make(chan struct{})}
	s.Mux.Handle("GET /v1/info", s.Member(s.handleInfo))
	s.Mux.Handle("GET /v1/audit", s.Member(s.handleAudit))
	s.registerFS()
	s.registerFile()
	s.registerJobs()
	s.registerSystem()
	s.registerPower()
	s.registerUpdate()
	s.registerDesktop()
	s.registerLive()
	s.registerStart()
	s.registerTrust()
	return s
}

// Member wraps h so only current group members (valid, unrevoked certificate)
// reach it, plus local callers served through ServeLocal; the caller is
// available through PeerFrom.
func (s *Server) Member(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := localPeer(r); ok {
			s.audited(p, h, w, r.WithContext(context.WithValue(r.Context(), peerKey{}, p)))
			return
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			s.auditReject(r, nil, CodeNotMember)
			WriteError(w, http.StatusForbidden, CodeNotMember, "client certificate required")
			return
		}
		cert := r.TLS.PeerCertificates[0]
		if err := s.Trust.VerifyPeer(cert); err != nil {
			code := CodeNotMember
			if errors.Is(err, identity.ErrRevoked) {
				code = CodeRevoked
			}
			s.auditReject(r, cert, code)
			WriteError(w, http.StatusForbidden, code, err.Error())
			return
		}
		fp := identity.Fingerprint(cert.PublicKey.(ed25519.PublicKey)) // VerifyPeer guarantees Ed25519
		p := Peer{Name: cert.Subject.CommonName, FP: fp}
		s.audited(p, h, w, r.WithContext(context.WithValue(r.Context(), peerKey{}, p)))
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	info := s.Self
	rl := s.Trust.Revocations()
	info.RevocationVersion, info.RevocationDigest = rl.Version, rl.Digest()
	WriteJSON(w, http.StatusOK, info)
}
