package peerapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rigcontrol/internal/netguard"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/trust"
)

// Join requests (spec 7.2). A machine in no group asks a host to let it in
// with POST /v1/pair/request over its self-signed identity, pinning the
// host's fingerprint from discovery. The response is one long-lived stream of
// newline-delimited JSON: first {"id","code","expires"}, then one outcome.
// Both ends derive the code from this TLS connection (pairing.ChannelCode)
// and the owner compares the two screens before clicking Allow on the host,
// so the membership must travel on the same connection: it is the second
// event of the same response.

const pairRequestPath = "/v1/pair/request"

var (
	// ErrJoinDenied: the owner clicked Deny on the host.
	ErrJoinDenied = errors.New("the join request was denied")
	// ErrJoinExpired: nobody answered the request within pairing.RequestTTL.
	ErrJoinExpired = errors.New("nobody answered the join request in time")
	// ErrJoinReplaced: this machine sent the same host a newer request.
	ErrJoinReplaced = errors.New("a newer join request from this PC replaced this one")
	// ErrJoinerGone: the joiner stopped waiting before it could be let in.
	ErrJoinerGone = errors.New("the PC that asked to join is no longer waiting")
	// ErrCodeMismatch: the host's code differs from this end's (a relay).
	ErrCodeMismatch = errors.New("the host computed another code for this connection (the connection is being relayed)")
)

// PairPending is the host's first answer: the request is waiting for the
// owner. Code is the one this end computed (equal to the host's).
type PairPending struct {
	ID      string    `json:"id"`
	Code    string    `json:"code"`
	Expires time.Time `json:"expires"`
}

type pairRequestReq struct {
	Name string `json:"name"`
	// ListenPort is the joiner's peer API port (0: not given), a hint as in
	// pairFinishReq.
	ListenPort int `json:"listen_port,omitempty"`
}

type pairEventError struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// pairEvent is one line of the join request's response stream.
type pairEvent struct {
	ID      string    `json:"id,omitempty"`
	Code    string    `json:"code,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// Outcome is a pairing.Outcome, or "error" with Error set.
	Outcome     string                `json:"outcome,omitempty"`
	MemberCert  []byte                `json:"member_cert,omitempty"`
	CACert      []byte                `json:"ca_cert,omitempty"`
	HostCert    []byte                `json:"host_cert,omitempty"` // the host's member certificate
	Revocations *trust.RevocationList `json:"revocations,omitempty"`
	Error       *pairEventError       `json:"error,omitempty"`
}

// sourceAllowed applies the LAN-only rule to a request's source address.
func (s *Server) sourceAllowed(ip net.IP) bool {
	if s.SourceAllowed != nil {
		return s.SourceAllowed(ip)
	}
	return netguard.Allowed(ip, nil)
}

func (s *Server) revoked(fp string) bool {
	for _, f := range s.Trust.Revocations().Fingerprints {
		if f == fp {
			return true
		}
	}
	return false
}

// nameTaken explains why name cannot be given to the machine with key fp: the
// registry knows another key under it.
func (s *Server) nameTaken(name, fp string) (string, bool) {
	if s.Peers == nil {
		return "", false
	}
	known, err := s.Peers.Resolve(name)
	if err != nil || known.Fingerprint == "" || known.Fingerprint == fp {
		return "", false
	}
	return fmt.Sprintf(
		"%s already knows another machine (another key) named %q; if that PC was reinstalled, run `rc forget %s --yes` on %s first, or give this PC another \"name\" in config.json",
		s.Self.Name, name, name, s.Self.Name), true
}

// membership is what an admitted machine receives.
type membership struct {
	cert, caCert *x509.Certificate
	rl           trust.RevocationList
}

// admit is the end of every pairing: it signs pub as member name, registers
// the machine and reports the address it says it listens on (OnPaired), as
// the IP of r's connection and listenPort (0: none).
func (s *Server) admit(r *http.Request, name, fp string, pub ed25519.PublicKey, listenPort int) (membership, *Error) {
	cert, err := s.Trust.SignJoiner(pub, name)
	if err != nil {
		if errors.Is(err, trust.ErrNotCAHolder) {
			status, code, msg := pairFailure(err)
			return membership{}, &Error{Status: status, Code: code, Message: msg}
		}
		return membership{}, &Error{Status: http.StatusInternalServerError, Code: CodeInternal, Message: "could not sign the member certificate"}
	}
	caCert := s.Trust.CACert()
	if caCert == nil {
		return membership{}, &Error{Status: http.StatusInternalServerError, Code: CodeInternal, Message: "this machine left the group"}
	}
	if s.Peers != nil {
		if err := s.Peers.Upsert(peers.Peer{Name: name, Fingerprint: fp, LastSeen: time.Now().UTC()}); err != nil {
			return membership{}, &Error{Status: http.StatusConflict, Code: CodeExists, Message: "could not register the machine: " + err.Error()}
		}
	}
	if s.OnPaired != nil && listenPort > 0 && listenPort <= 65535 {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			s.OnPaired(name, fp, net.JoinHostPort(host, strconv.Itoa(listenPort)))
		}
	}
	return membership{cert: cert, caCert: caCert, rl: s.Trust.Revocations()}, nil
}

// handlePairRequest queues a join request and holds the response open until
// the owner decides, the request expires or the joiner goes away.
func (s *Server) handlePairRequest(w http.ResponseWriter, r *http.Request) {
	p := PeerFrom(r.Context())
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	if !s.sourceAllowed(ip) {
		pairDeny(w, r, http.StatusForbidden, CodeForbidden, "join requests are accepted only from the local network")
		return
	}
	reqs := s.PairRequests
	if reqs == nil {
		pairDeny(w, r, http.StatusServiceUnavailable, CodeUnavailable, "join requests are not available on this node")
		return
	}
	if err := reqs.Attempt(ip.String()); err != nil {
		pairDeny(w, r, http.StatusTooManyRequests, CodeRateLimited, "too many join requests from this address; try again in a minute")
		return
	}
	var req pairRequestReq
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if !rpath.ValidName(name) {
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "name must be 2-63 letters, digits or '-', not starting with '-'")
		return
	}
	noteAudit(r, "name", name)
	cert := r.TLS.PeerCertificates[0] // pairRoute checked
	switch {
	case p.FP == s.Trust.Fingerprint():
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "a PC cannot ask itself to join")
		return
	case s.revoked(p.FP):
		pairDeny(w, r, http.StatusForbidden, CodeRevoked, "this machine's key has been revoked from the group")
		return
	case s.Trust.VerifyPeer(cert) == nil:
		pairDeny(w, r, http.StatusConflict, CodeAlreadyMember, "this PC is already in "+s.Self.Name+"'s group")
		return
	}
	if msg, taken := s.nameTaken(name, p.FP); taken {
		pairDeny(w, r, http.StatusConflict, CodeNameTaken, msg)
		return
	}
	code, err := pairing.ChannelCode(*r.TLS, p.FP, s.Trust.Fingerprint())
	if err != nil {
		pairDeny(w, r, http.StatusInternalServerError, CodeInternal, "could not derive the pairing code")
		return
	}
	pr, wait, err := reqs.Add(pairing.Request{Name: name, Fingerprint: p.FP, IP: ip.String(), Code: code})
	if err != nil {
		pairDeny(w, r, http.StatusTooManyRequests, CodeTooManyRequests,
			fmt.Sprintf("%d other PCs are already waiting to join through %s; answer those first", pairing.MaxRequests, s.Self.Name))
		return
	}
	noteAudit(r, "id", pr.ID)
	pub := cert.PublicKey.(ed25519.PublicKey) // pairRoute checked

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	send := func(ev pairEvent) error {
		if err := json.NewEncoder(w).Encode(ev); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	}
	// gone ends a request whose joiner went away; a decision that raced
	// with that is told so.
	gone := func() {
		noteAudit(r, "outcome", "cancelled")
		if !reqs.Remove(pr.ID) {
			if d := <-wait; d.Done != nil {
				d.Done <- ErrJoinerGone
			}
		}
	}
	if send(pairEvent{ID: pr.ID, Code: code, Expires: pr.Expires}) != nil {
		gone()
		return
	}
	timer := time.NewTimer(pairing.RequestTTL)
	defer timer.Stop()
	for {
		select {
		case d := <-wait:
			s.pairDecided(r, d, name, p.FP, pub, req.ListenPort, send)
			return
		case <-timer.C:
			reqs.Sweep() // delivers Expired to wait once the request's time is up
			timer.Reset(time.Second)
		case <-r.Context().Done():
			gone()
			return
		}
	}
}

// pairDecided sends the outcome of a join request on its stream; on Allowed
// it admits the joiner first, exactly as pair/finish does.
func (s *Server) pairDecided(r *http.Request, d pairing.Decision, name, fp string, pub ed25519.PublicKey, listenPort int, send func(pairEvent) error) {
	reply := func(err error) {
		if d.Done != nil {
			d.Done <- err
		}
	}
	if d.Outcome != pairing.Allowed {
		noteAudit(r, "outcome", string(d.Outcome))
		_ = send(pairEvent{Outcome: string(d.Outcome)})
		reply(nil)
		return
	}
	if s.revoked(fp) {
		e := &Error{Status: http.StatusForbidden, Code: CodeRevoked, Message: "this machine's key has been revoked from the group"}
		s.pairFailed(r, e, send)
		reply(e)
		return
	}
	m, e := s.admit(r, name, fp, pub, listenPort)
	if e != nil {
		s.pairFailed(r, e, send)
		reply(e)
		return
	}
	noteAudit(r, "outcome", string(pairing.Allowed))
	rl := m.rl
	err := send(pairEvent{
		Outcome:     string(pairing.Allowed),
		MemberCert:  m.cert.Raw,
		CACert:      m.caCert.Raw,
		HostCert:    s.Trust.Identity().Cert.Raw,
		Revocations: &rl,
	})
	if err != nil {
		err = ErrJoinerGone
	}
	reply(err)
}

func (s *Server) pairFailed(r *http.Request, e *Error, send func(pairEvent) error) {
	noteAudit(r, "outcome", "error")
	noteAudit(r, "error", e.Message)
	_ = send(pairEvent{Outcome: "error", Error: &pairEventError{Status: e.Status, Code: e.Code, Message: e.Message}})
}

// DecidePairRequest answers the waiting join request whose id, fingerprint or
// name is key with pairing.Allowed or pairing.Denied. Allowing needs the CA
// key (trust.ErrNotCAHolder, and the request keeps waiting) and returns once
// the joiner was admitted and sent its membership on the request's stream
// (ErrJoinerGone when it stopped waiting, or the *Error admitting it failed
// with). Unknown, decided or expired requests give pairing.ErrUnknownRequest.
func (s *Server) DecidePairRequest(ctx context.Context, key string, o pairing.Outcome) (pairing.Request, error) {
	reqs := s.PairRequests
	if reqs == nil {
		return pairing.Request{}, pairing.ErrUnknownRequest
	}
	pr, err := reqs.Find(key)
	if err != nil {
		return pairing.Request{}, err
	}
	d := pairing.Decision{Outcome: o}
	var done chan error
	switch o {
	case pairing.Allowed:
		if !s.Trust.IsCAHolder() {
			return pr, trust.ErrNotCAHolder
		}
		done = make(chan error, 1)
		d.Done = done
	case pairing.Denied:
	default:
		return pr, fmt.Errorf("peerapi: a join request can only be allowed or denied, not %q", o)
	}
	if err := reqs.Decide(pr.ID, d); err != nil {
		return pr, err
	}
	if done == nil {
		return pr, nil
	}
	select {
	case err := <-done:
		return pr, err
	case <-ctx.Done():
		return pr, ctx.Err()
	}
}

// RequestJoin asks the machine at addr, whose key fingerprint hostFP came
// from discovery, to let this machine in under name, and waits (until ctx
// ends) for the owner to answer there. pending, when non-nil, gets the code
// to show as soon as the host has queued the request. On Allow the membership
// sent on the same connection is installed and the host returned, as Join
// does; Deny, expiry and replacement give ErrJoinDenied, ErrJoinExpired and
// ErrJoinReplaced, a host refusal an *Error.
func RequestJoin(ctx context.Context, st *trust.State, addr, hostFP, name string, listenPort int, pending func(PairPending)) (peers.Peer, error) {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by the pin to hostFP below
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return currentCert(st), nil
		},
		VerifyConnection: func(cs tls.ConnectionState) error {
			fp, err := leafFingerprint(cs)
			if err != nil {
				return err
			}
			if fp != hostFP {
				return fmt.Errorf("%w: machine at %s has fingerprint %s, want %s", ErrWrongMachine, addr, fp, hostFP)
			}
			return nil
		},
	}
	tr := &http.Transport{
		TLSClientConfig:       cfg,
		ForceAttemptHTTP2:     true,
		DisableKeepAlives:     true,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		HTTP2:                 &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 10 * time.Second},
	}
	defer tr.CloseIdleConnections()
	body, err := json.Marshal(pairRequestReq{Name: name, ListenPort: listenPort})
	if err != nil {
		return peers.Peer{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+pairRequestPath, bytes.NewReader(body))
	if err != nil {
		return peers.Peer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return peers.Peer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return peers.Peer{}, decodeError(resp)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return peers.Peer{}, errors.New("pairing: reply was not sent over TLS")
	}
	code, err := pairing.ChannelCode(*resp.TLS, st.Fingerprint(), hostFP)
	if err != nil {
		return peers.Peer{}, err
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
	next := func() (pairEvent, error) {
		var ev pairEvent
		if err := dec.Decode(&ev); err != nil {
			if ctx.Err() != nil {
				return ev, ctx.Err()
			}
			return ev, fmt.Errorf("pairing: lost the connection to %s: %w", addr, err)
		}
		return ev, nil
	}
	first, err := next()
	if err != nil {
		return peers.Peer{}, err
	}
	if first.Code != code {
		return peers.Peer{}, ErrCodeMismatch
	}
	if pending != nil {
		pending(PairPending{ID: first.ID, Code: code, Expires: first.Expires})
	}
	ev, err := next()
	if err != nil {
		return peers.Peer{}, err
	}
	switch ev.Outcome {
	case string(pairing.Allowed):
		return acceptPairEvent(st, ev, resp.TLS.PeerCertificates[0], addr, hostFP)
	case string(pairing.Denied):
		return peers.Peer{}, ErrJoinDenied
	case string(pairing.Expired):
		return peers.Peer{}, ErrJoinExpired
	case string(pairing.Replaced):
		return peers.Peer{}, ErrJoinReplaced
	case "error":
		if ev.Error != nil {
			return peers.Peer{}, &Error{Status: ev.Error.Status, Code: ev.Error.Code, Message: ev.Error.Message}
		}
	}
	return peers.Peer{}, fmt.Errorf("pairing: unexpected answer %q from %s", ev.Outcome, addr)
}

// acceptPairEvent installs the membership of an "allowed" event. tlsHost is
// the certificate the host presented on the request's connection: the host
// may have created its group (and got its member certificate) only when the
// owner clicked Allow, so the member certificate it sends must be for the
// same key, and that key must be an unrevoked member of the group offered.
func acceptPairEvent(st *trust.State, ev pairEvent, tlsHost *x509.Certificate, addr, hostFP string) (peers.Peer, error) {
	if ev.Revocations == nil {
		return peers.Peer{}, errors.New("pairing: the host sent no revocation list")
	}
	memberCert, err := x509.ParseCertificate(ev.MemberCert)
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: member certificate: %w", err)
	}
	caCert, err := x509.ParseCertificate(ev.CACert)
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: CA certificate: %w", err)
	}
	hostCert, err := x509.ParseCertificate(ev.HostCert)
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: host certificate: %w", err)
	}
	sent, ok1 := hostCert.PublicKey.(ed25519.PublicKey)
	seen, ok2 := tlsHost.PublicKey.(ed25519.PublicKey)
	if !ok1 || !ok2 || !sent.Equal(seen) {
		return peers.Peer{}, errors.New("pairing: the host sent a certificate for another key")
	}
	if err := checkHost(hostCert, caCert, *ev.Revocations); err != nil {
		return peers.Peer{}, err
	}
	if err := st.AcceptMembership(memberCert, caCert, *ev.Revocations); err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: %w", err)
	}
	return peers.Peer{Name: strings.ToLower(hostCert.Subject.CommonName), Fingerprint: hostFP, Addr: addr}, nil
}

// ResponseError turns a non-2xx peer or local API response into an *Error.
func ResponseError(resp *http.Response) error { return decodeError(resp) }
