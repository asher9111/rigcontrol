package peerapi

import (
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

	"rigcontrol/internal/audit"
	"rigcontrol/internal/netguard"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/trust"
)

// Join requests (spec 7.2), confirmed on both screens. A machine in no group
// asks a host with POST /v1/pair/request over its self-signed identity,
// pinning the host's fingerprint from discovery. Request and response are one
// full-duplex HTTP/2 stream of newline-delimited JSON, so everything happens
// on the TLS connection the code is bound to:
//
//	joiner → {"name","listen_port","commit"}     commit = pairing.Commit(Nj)
//	host   ← {"phase":"nonce","nonce":Nh}
//	joiner → {"nonce":Nj}                        host checks the commitment
//	host   ← {"phase":"code","id","code","expires"}   both compute the code
//	          … the host's owner compares the codes and clicks Allow …
//	host   ← {"phase":"approved"}
//	          … the joiner's user confirms (or declines) …
//	joiner → {"confirm":true} | {"decline":true}
//	host   ← {"outcome":"allowed", membership…} | {"outcome":"declined"}
//
// or at any point a final {"outcome":"denied"|"expired"|"replaced"} or
// {"outcome":"error","error":{…}}. Nothing is signed or registered before the
// joiner confirms.

// codeWait is how long the joiner waits for the host's code after revealing
// its nonce. The host answers at once; a relay trying host connections for a
// matching code needs time, so it gets only as many tries as fit in here
// (and in the host's nonce budget).
var codeWait = 10 * time.Second

const (
	pairRequestPath = "/v1/pair/request"
	revealTimeout   = 30 * time.Second // for the joiner's nonce after the host's
	declineWait     = 5 * time.Second  // for the host to acknowledge a decline
)

var (
	// ErrJoinDenied: the owner clicked Deny on the host.
	ErrJoinDenied = errors.New("the join request was denied")
	// ErrJoinExpired: the request was not finished within pairing.RequestTTL.
	ErrJoinExpired = errors.New("the join request was not finished in time")
	// ErrJoinReplaced: this machine sent the same host a newer request.
	ErrJoinReplaced = errors.New("a newer join request from this PC replaced this one")
	// ErrJoinDeclined: this machine's user declined after the host allowed.
	ErrJoinDeclined = errors.New("the join was declined on this PC")
	// ErrCodeMismatch: the host's code differs from this end's (a relay).
	ErrCodeMismatch = errors.New("the host computed another code for this connection (the connection is being relayed)")
	// ErrWrongCode: Allow named another code than the request's.
	ErrWrongCode = errors.New("the code does not match the join request")
	// ErrNoCode: the host did not send its code soon after the reveal.
	ErrNoCode = errors.New("the other PC did not answer with a code in time (the connection may be relayed); try again")
)

// PairPending is the request waiting on the host, with the code both ends
// computed.
type PairPending struct {
	ID      string    `json:"id"`
	Code    string    `json:"code"`
	Expires time.Time `json:"expires"`
}

// pairJoinerMsg is one line the joiner sends.
type pairJoinerMsg struct {
	Name       string `json:"name,omitempty"`
	ListenPort int    `json:"listen_port,omitempty"` // a hint, as in pairFinishReq
	Commit     []byte `json:"commit,omitempty"`
	Nonce      []byte `json:"nonce,omitempty"`
	Confirm    bool   `json:"confirm,omitempty"`
	Decline    bool   `json:"decline,omitempty"`
}

type pairEventError struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// pairEvent is one line the host sends.
type pairEvent struct {
	Phase   string    `json:"phase,omitempty"` // "nonce", "code", "approved"
	Nonce   []byte    `json:"nonce,omitempty"`
	ID      string    `json:"id,omitempty"`
	Code    string    `json:"code,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// Outcome ends the stream: a pairing.Outcome, "declined" or "error".
	Outcome     string                `json:"outcome,omitempty"`
	MemberCert  []byte                `json:"member_cert,omitempty"`
	CACert      []byte                `json:"ca_cert,omitempty"`
	HostCert    []byte                `json:"host_cert,omitempty"` // the host's member certificate
	Revocations *trust.RevocationList `json:"revocations,omitempty"`
	Error       *pairEventError       `json:"error,omitempty"`
}

const outcomeDeclined = "declined"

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

// caHolder names a PC of this group that holds the CA key ("" unknown).
func (s *Server) caHolder() string {
	if s.CAHolderName == nil {
		return ""
	}
	return s.CAHolderName()
}

// NotCAHolderMessage explains that a member without the CA key cannot let
// PCs in, naming holder when known.
func NotCAHolderMessage(holder string) string {
	msg := "this PC does not hold the group CA key, so it cannot let PCs in; "
	if holder != "" {
		return msg + "ask " + holder + " instead"
	}
	return msg + "ask the PC that created the group instead"
}

// EndStreams ends every join request stream with a shutting_down error; call
// it before shutting the server down. Later requests are refused.
func (s *Server) EndStreams() {
	s.endOnce.Do(func() { close(s.ending) })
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

// joinerLine is a line read from the joiner, or the read error ending them.
type joinerLine struct {
	m   pairJoinerMsg
	err error
}

// handlePairRequest runs one join request (see the protocol above).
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
	select {
	case <-s.ending:
		pairDeny(w, r, http.StatusServiceUnavailable, CodeShuttingDown, s.Self.Name+" is shutting down")
		return
	default:
	}
	if r.ProtoMajor != 2 {
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "join requests need HTTP/2")
		return
	}
	if err := reqs.Attempt(ip.String()); err != nil {
		pairLimited(w, r, s.Self.Name, err)
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	var hello pairJoinerMsg
	if err := dec.Decode(&hello); err != nil {
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "invalid join request")
		return
	}
	name := strings.ToLower(strings.TrimSpace(hello.Name))
	if !rpath.ValidName(name) {
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "name must be 2-63 letters, digits or '-', not starting with '-'")
		return
	}
	noteAudit(r, "name", name)
	noteAudit(r, "ip", ip.String())
	cert := r.TLS.PeerCertificates[0] // pairRoute checked
	switch {
	case len(hello.Commit) != 32:
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "the join request has no nonce commitment")
		return
	case p.FP == s.Trust.Fingerprint():
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "a PC cannot ask itself to join")
		return
	case s.revoked(p.FP):
		pairDeny(w, r, http.StatusForbidden, CodeRevoked, "this machine's key has been revoked from the group")
		return
	case s.Trust.VerifyPeer(cert) == nil:
		pairDeny(w, r, http.StatusConflict, CodeAlreadyMember, "this PC is already in "+s.Self.Name+"'s group")
		return
	case s.Trust.IsMember() && !s.Trust.IsCAHolder():
		holder := s.caHolder()
		noteAudit(r, "error", "not a CA holder")
		var b errorBody
		b.Error.Code, b.Error.Message, b.CAHolder = CodeNotCAHolder, NotCAHolderMessage(holder), holder
		WriteJSON(w, http.StatusConflict, b)
		return
	}
	if msg, taken := s.nameTaken(name, p.FP); taken {
		pairDeny(w, r, http.StatusConflict, CodeNameTaken, msg)
		return
	}
	if err := reqs.Room(p.FP, ip.String()); err != nil {
		msg := fmt.Sprintf("%d other PCs are already waiting to join through %s; answer those first", pairing.MaxRequests, s.Self.Name)
		if errors.Is(err, pairing.ErrTooManyFromIP) {
			msg = "too many join requests from this address are waiting"
		}
		pairDeny(w, r, http.StatusTooManyRequests, CodeTooManyRequests, msg)
		return
	}

	if err := reqs.IssueNonce(); err != nil {
		pairLimited(w, r, s.Self.Name, err)
		return
	}

	// From here on the reply is the event stream.
	done := make(chan struct{})
	defer close(done)
	lines := make(chan joinerLine)
	go func() {
		for {
			var m pairJoinerMsg
			err := dec.Decode(&m)
			select {
			case lines <- joinerLine{m, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	send := func(ev pairEvent) error {
		if err := json.NewEncoder(w).Encode(ev); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	}
	fail := func(status int, code, msg string) {
		noteAudit(r, "outcome", "error")
		noteAudit(r, "error", msg)
		_ = send(pairEvent{Outcome: "error", Error: &pairEventError{Status: status, Code: code, Message: msg}})
	}

	// abandoned counts a stream dropped after our nonce, before the reveal:
	// what a relay trying host connections for a matching code does.
	abandoned := func() {
		noteAudit(r, "outcome", "abandoned before reveal")
		if reqs.Abandoned() {
			s.auditRelay(r, p, ip.String())
		}
	}
	hostNonce := pairing.NewNonce()
	if send(pairEvent{Phase: "nonce", Nonce: hostNonce}) != nil {
		abandoned()
		return
	}
	var reveal pairJoinerMsg
	select {
	case l := <-lines:
		if l.err != nil {
			abandoned()
			return
		}
		reveal = l.m
	case <-time.After(revealTimeout):
		abandoned()
		fail(http.StatusBadRequest, CodeBadRequest, "the joiner did not reveal its nonce")
		return
	case <-r.Context().Done():
		abandoned()
		return
	case <-s.ending:
		fail(http.StatusServiceUnavailable, CodeShuttingDown, s.Self.Name+" is shutting down")
		return
	}
	if !pairing.CheckCommit(hello.Commit, reveal.Nonce) {
		fail(http.StatusForbidden, CodeForbidden, "the joiner's nonce does not match its commitment")
		return
	}
	code, err := pairing.ChannelCode(*r.TLS, p.FP, s.Trust.Fingerprint(), reveal.Nonce, hostNonce)
	if err != nil {
		fail(http.StatusInternalServerError, CodeInternal, "could not derive the pairing code")
		return
	}
	pr, wait, err := reqs.Add(pairing.Request{Name: name, Fingerprint: p.FP, IP: ip.String(), Code: code})
	if err != nil {
		fail(http.StatusTooManyRequests, CodeTooManyRequests, "too many PCs are already waiting to join through "+s.Self.Name)
		return
	}
	noteAudit(r, "id", pr.ID)
	s.auditWaiting(r, p, pr)
	defer reqs.Remove(pr.ID) // whatever ends the stream ends the request
	if send(pairEvent{Phase: "code", ID: pr.ID, Code: code, Expires: pr.Expires}) != nil {
		noteAudit(r, "outcome", "cancelled")
		return
	}

	pub := cert.PublicKey.(ed25519.PublicKey) // pairRoute checked
	approved := false
	timer := time.NewTimer(pairing.RequestTTL)
	defer timer.Stop()
	for {
		select {
		case d := <-wait:
			if d.Outcome == pairing.Allowed {
				approved = true
				noteAudit(r, "approved", true)
				if send(pairEvent{Phase: "approved"}) != nil {
					noteAudit(r, "outcome", "cancelled")
					return
				}
				continue
			}
			noteAudit(r, "outcome", string(d.Outcome))
			_ = send(pairEvent{Outcome: string(d.Outcome)})
			return
		case l := <-lines:
			switch {
			case l.err != nil:
				noteAudit(r, "outcome", "cancelled")
				return
			case l.m.Decline:
				noteAudit(r, "outcome", outcomeDeclined)
				_ = send(pairEvent{Outcome: outcomeDeclined})
				return
			case l.m.Confirm && approved:
				if !reqs.Remove(pr.ID) {
					// Denied or expired at the same moment.
					d := <-wait
					noteAudit(r, "outcome", string(d.Outcome))
					_ = send(pairEvent{Outcome: string(d.Outcome)})
					return
				}
				s.pairConfirmed(r, name, p.FP, pub, hello.ListenPort, send, fail)
				return
			default:
				fail(http.StatusBadRequest, CodeBadRequest, "unexpected message from the joiner")
				return
			}
		case <-timer.C:
			reqs.Sweep() // delivers Expired to wait once the request's time is up
			timer.Reset(time.Second)
		case <-r.Context().Done():
			noteAudit(r, "outcome", "cancelled")
			return
		case <-s.ending:
			fail(http.StatusServiceUnavailable, CodeShuttingDown, s.Self.Name+" is shutting down")
			return
		}
	}
}

// pairConfirmed admits a joiner whose request the owner allowed and whose
// user confirmed, exactly as pair/finish does, and sends the membership. A
// machine in no group creates its group first (named after itself, as
// `rc group create <its name>`): the first PC becomes the main PC only when a
// join actually completes. If the membership cannot be sent, a registry entry
// made for it is removed again.
func (s *Server) pairConfirmed(r *http.Request, name, fp string, pub ed25519.PublicKey, listenPort int, send func(pairEvent) error, fail func(int, string, string)) {
	if s.revoked(fp) {
		fail(http.StatusForbidden, CodeRevoked, "this machine's key has been revoked from the group")
		return
	}
	s.allowMu.Lock()
	created := false
	if !s.Trust.IsMember() {
		if err := s.Trust.CreateGroup(s.Self.Name, false); err != nil && !errors.Is(err, trust.ErrAlreadyInGroup) {
			s.allowMu.Unlock()
			fail(http.StatusInternalServerError, CodeInternal, "could not create the group")
			return
		} else if err == nil {
			created = true
		}
	}
	s.allowMu.Unlock()
	if created {
		noteAudit(r, "group_created", s.Self.Name)
		if s.OnGroupCreated != nil {
			s.OnGroupCreated()
		}
	}
	registered := false
	if s.Peers != nil {
		_, registered = s.Peers.ByFingerprint(fp)
	}
	m, e := s.admit(r, name, fp, pub, listenPort)
	if e != nil {
		fail(e.Status, e.Code, e.Message)
		return
	}
	rl := m.rl
	err := send(pairEvent{
		Outcome:     string(pairing.Allowed),
		MemberCert:  m.cert.Raw,
		CACert:      m.caCert.Raw,
		HostCert:    s.Trust.Identity().Cert.Raw,
		Revocations: &rl,
	})
	if err != nil {
		noteAudit(r, "outcome", "cancelled")
		if s.Peers != nil && !registered {
			if p, ok := s.Peers.ByFingerprint(fp); ok {
				_ = s.Peers.Remove(p.Name)
			}
		}
		return
	}
	noteAudit(r, "outcome", string(pairing.Allowed))
}

// pairLimited refuses a join request over a limit.
func pairLimited(w http.ResponseWriter, r *http.Request, self string, err error) {
	switch {
	case errors.Is(err, pairing.ErrPaused):
		pairDeny(w, r, http.StatusServiceUnavailable, CodeJoinPaused,
			"join requests to "+self+" are paused for a few minutes: something on the network started and dropped several of them")
	case errors.Is(err, pairing.ErrBusy):
		pairDeny(w, r, http.StatusTooManyRequests, CodeRateLimited, "too many join requests to "+self+" right now; try again in a minute")
	default:
		pairDeny(w, r, http.StatusTooManyRequests, CodeRateLimited, "too many join requests from this address; try again in a minute")
	}
}

// auditRelay records that join requests were paused because several were
// dropped after the host's nonce, as a relay trying codes would.
func (s *Server) auditRelay(r *http.Request, p Peer, ip string) {
	if s.Audit == nil {
		return
	}
	s.Audit.Write(audit.Event{
		Time: time.Now().UTC(), Peer: p.Name, PeerFP: p.FP, Action: r.Pattern, Result: "paused",
		Args: map[string]any{"warning": fmt.Sprintf("possible relay: %d join requests were dropped before revealing their nonce; join requests paused for %s",
			pairing.MaxAbandoned, pairing.PauseFor), "ip": ip},
	})
}

// auditWaiting records a join request as soon as it waits for the owner (the
// request's own event is written when it ends).
func (s *Server) auditWaiting(r *http.Request, p Peer, pr pairing.Request) {
	if s.Audit == nil {
		return
	}
	s.Audit.Write(audit.Event{
		Time: time.Now().UTC(), Peer: p.Name, PeerFP: p.FP, Action: r.Pattern,
		Args: map[string]any{"name": pr.Name, "id": pr.ID, "ip": pr.IP}, Result: "waiting",
	})
}

// PairDecision is what DecidePairRequest did.
type PairDecision struct {
	Request pairing.Request
}

// DecidePairRequest answers the pending join request whose id, fingerprint or
// name is key. Allowed needs code, the code shown for that request
// (ErrWrongCode otherwise); a member without the CA key gets
// trust.ErrNotCAHolder. The joiner then confirms on its own screen before it
// is admitted (and before a machine in no group creates its group). Unknown, ended or expired requests give
// pairing.ErrUnknownRequest; allowing twice pairing.ErrNotWaiting.
func (s *Server) DecidePairRequest(key, code string, o pairing.Outcome) (PairDecision, error) {
	reqs := s.PairRequests
	if reqs == nil {
		return PairDecision{}, pairing.ErrUnknownRequest
	}
	switch o {
	case pairing.Denied:
		pr, err := reqs.Find(key)
		if err != nil {
			return PairDecision{}, err
		}
		return PairDecision{Request: pr}, reqs.Deny(pr.ID)
	case pairing.Allowed:
	default:
		return PairDecision{}, fmt.Errorf("peerapi: a join request can only be allowed or denied, not %q", o)
	}
	s.allowMu.Lock()
	defer s.allowMu.Unlock()
	pr, err := reqs.Find(key)
	if err != nil {
		return PairDecision{}, err
	}
	d := PairDecision{Request: pr}
	if !pairing.SameCode(code, pr.Code) {
		return d, ErrWrongCode
	}
	if pr.State != pairing.StateWaiting {
		return d, pairing.ErrNotWaiting
	}
	if s.Trust.IsMember() && !s.Trust.IsCAHolder() {
		return d, trust.ErrNotCAHolder
	}
	if err := reqs.Approve(pr.ID); err != nil {
		return d, err
	}
	d.Request.State = pairing.StateApproved
	return d, nil
}

// JoinHooks follow a join request on the joiner.
type JoinHooks struct {
	// Code is called when the request waits on the host, with the code both
	// ends computed (to show for comparison).
	Code func(PairPending)
	// Approved is called when the host's owner allowed, before Confirm.
	Approved func()
	// Confirm runs (on its own goroutine) after Approved and blocks until
	// this machine's user confirms (true) or declines (false); an error (or
	// ctx ending) declines too and is returned. nil declines.
	Confirm func(ctx context.Context) (bool, error)
}

type confirmAnswer struct {
	ok  bool
	err error
}

type eventOrErr struct {
	ev  pairEvent
	err error
}

// RequestJoin asks the machine at addr, whose key fingerprint hostFP came
// from discovery, to let this machine in under name, and follows the request
// until it ends (or ctx does). Only after the host's owner allowed and
// hooks.Confirm confirmed is the membership sent and installed, on the same
// connection, and the host returned, as Join does. Deny, expiry, replacement
// and declining give ErrJoinDenied, ErrJoinExpired, ErrJoinReplaced and
// ErrJoinDeclined, a host refusal an *Error.
func RequestJoin(ctx context.Context, st *trust.State, addr, hostFP, name string, listenPort int, hooks JoinHooks) (peers.Peer, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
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

	// The request body stays open: the joiner's later lines go on it.
	pr, pw := io.Pipe()
	out := make(chan pairJoinerMsg, 4)
	go func() {
		enc := json.NewEncoder(pw)
		for m := range out {
			if enc.Encode(m) != nil {
				break
			}
		}
		pw.Close()
	}()
	defer close(out)
	joinerNonce := pairing.NewNonce()
	out <- pairJoinerMsg{Name: name, ListenPort: listenPort, Commit: pairing.Commit(joinerNonce)}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+pairRequestPath, pr)
	if err != nil {
		return peers.Peer{}, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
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
	evs := make(chan eventOrErr)
	go func() {
		dec := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
		for {
			var ev pairEvent
			err := dec.Decode(&ev)
			select {
			case evs <- eventOrErr{ev, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	readErr := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("pairing: lost the connection to %s: %w", addr, err)
	}

	var answer chan confirmAnswer
	var declineTimer, codeTimer <-chan time.Time
	confirmed, declined := false, false
	const (
		stageNonce    = iota // waiting for the host's nonce
		stageCode            // nonce revealed; waiting for the host's code
		stageWaiting         // waiting for the host's owner
		stageApproved        // allowed; waiting for this PC's user
	)
	stage, code := stageNonce, ""
	for {
		var x eventOrErr
		select {
		case x = <-evs:
		case a := <-answer:
			answer = nil
			switch {
			case a.err != nil:
				out <- pairJoinerMsg{Decline: true} // best effort; the stream ends next
				return peers.Peer{}, a.err
			case a.ok:
				confirmed = true
				out <- pairJoinerMsg{Confirm: true}
			default:
				declined = true
				out <- pairJoinerMsg{Decline: true}
				declineTimer = time.After(declineWait)
			}
			continue
		case <-declineTimer:
			return peers.Peer{}, ErrJoinDeclined
		case <-codeTimer:
			return peers.Peer{}, ErrNoCode
		case <-ctx.Done():
			return peers.Peer{}, ctx.Err()
		}
		if x.err != nil {
			if declined {
				return peers.Peer{}, ErrJoinDeclined
			}
			return peers.Peer{}, readErr(x.err)
		}
		ev := x.ev
		switch {
		case ev.Phase == "nonce" && stage == stageNonce:
			if len(ev.Nonce) != pairing.NonceSize {
				return peers.Peer{}, errors.New("pairing: the host sent no nonce")
			}
			// The commitment went first, so the host chose its nonce without
			// knowing ours; only now is ours revealed.
			c, err := pairing.ChannelCode(*resp.TLS, st.Fingerprint(), hostFP, joinerNonce, ev.Nonce)
			if err != nil {
				return peers.Peer{}, err
			}
			out <- pairJoinerMsg{Nonce: joinerNonce}
			stage, code = stageCode, c
			codeTimer = time.After(codeWait)
		case ev.Phase == "code" && stage == stageCode:
			if ev.Code != code {
				return peers.Peer{}, ErrCodeMismatch
			}
			codeTimer = nil
			if hooks.Code != nil {
				hooks.Code(PairPending{ID: ev.ID, Code: code, Expires: ev.Expires})
			}
			stage = stageWaiting
		case ev.Phase == "approved" && stage == stageWaiting:
			stage = stageApproved
			if hooks.Approved != nil {
				hooks.Approved()
			}
			answer = make(chan confirmAnswer, 1)
			go func() {
				if hooks.Confirm == nil {
					answer <- confirmAnswer{}
					return
				}
				ok, err := hooks.Confirm(ctx)
				answer <- confirmAnswer{ok, err}
			}()
		case ev.Outcome == string(pairing.Allowed) && confirmed:
			return acceptPairEvent(st, ev, resp.TLS.PeerCertificates[0], addr, hostFP)
		case ev.Outcome == string(pairing.Denied):
			return peers.Peer{}, ErrJoinDenied
		case ev.Outcome == string(pairing.Expired):
			return peers.Peer{}, ErrJoinExpired
		case ev.Outcome == string(pairing.Replaced):
			return peers.Peer{}, ErrJoinReplaced
		case ev.Outcome == outcomeDeclined:
			return peers.Peer{}, ErrJoinDeclined
		case ev.Outcome == "error" && ev.Error != nil:
			return peers.Peer{}, &Error{Status: ev.Error.Status, Code: ev.Error.Code, Message: ev.Error.Message}
		default:
			return peers.Peer{}, fmt.Errorf("pairing: unexpected message from %s (phase %q, outcome %q)", addr, ev.Phase, ev.Outcome)
		}
	}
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
