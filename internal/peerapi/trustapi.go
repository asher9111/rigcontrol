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
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"rigcontrol/internal/identity"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/trust"
)

// gossipTimeout bounds each peer push in Gossip.
const gossipTimeout = 5 * time.Second

var errHostChanged = errors.New("pairing: host certificate changed between pairing steps")

func (s *Server) registerTrust() {
	// Pairing is open to machines that are not members yet; pairRoute audits it.
	s.Mux.Handle("POST /v1/pair/start", s.pairRoute(s.handlePairStart))
	s.Mux.Handle("POST /v1/pair/finish", s.pairRoute(s.handlePairFinish))
	s.Mux.Handle("POST /v1/trust/promote", s.Member(s.handlePromote))
	s.Mux.Handle("GET /v1/trust/revocations", s.Member(s.handleGetRevocations))
	s.Mux.Handle("POST /v1/trust/revocations", s.Member(s.handlePushRevocations))
}

type pairStartReq struct {
	Name string `json:"name"`
	MsgA []byte `json:"msg_a"`
}

type pairStartResp struct {
	Session string `json:"session"`
	MsgB    []byte `json:"msg_b"`
}

type pairFinishReq struct {
	Session       string `json:"session"`
	JoinerConfirm []byte `json:"joiner_confirm"`
	// ListenPort is the joiner's peer API port (0: not given). It is only a
	// hint: the host uses it after proving the joiner's key there.
	ListenPort int `json:"listen_port,omitempty"`
}

type pairFinishResp struct {
	MemberCert  []byte               `json:"member_cert"`
	CACert      []byte               `json:"ca_cert"`
	Revocations trust.RevocationList `json:"revocations"`
	HostConfirm []byte               `json:"host_confirm"`
}

type revocationsPushResp struct {
	Applied bool   `json:"applied"` // the receiver's list changed
	Result  string `json:"result"`  // trust.RevocationUpdate as text
	Version int    `json:"version"` // the receiver's version afterwards
}

// leafFingerprint returns the fingerprint of the Ed25519 leaf certificate the
// other side presented.
func leafFingerprint(cs tls.ConnectionState) (string, error) {
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("peerapi: peer presented no certificate")
	}
	pub, ok := cs.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("peerapi: peer key is not Ed25519")
	}
	return identity.Fingerprint(pub), nil
}

// pairRoute serves a route open to non-members. The caller is identified by
// the (possibly self-signed) certificate it presented and the request is
// audited like a member request.
func (s *Server) pairRoute(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			s.auditReject(r, nil, CodeForbidden)
			WriteError(w, http.StatusForbidden, CodeForbidden, "client certificate required")
			return
		}
		fp, err := leafFingerprint(*r.TLS)
		if err != nil {
			var cert *x509.Certificate
			if len(r.TLS.PeerCertificates) > 0 {
				cert = r.TLS.PeerCertificates[0]
			}
			s.auditReject(r, cert, CodeForbidden)
			WriteError(w, http.StatusForbidden, CodeForbidden, "an Ed25519 client certificate is required")
			return
		}
		p := Peer{Name: r.TLS.PeerCertificates[0].Subject.CommonName, FP: fp}
		s.audited(p, h, w, r.WithContext(context.WithValue(r.Context(), peerKey{}, p)))
	})
}

// pairDeny refuses a pairing request and records why in the audit event.
func pairDeny(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	noteAudit(r, "error", msg)
	WriteError(w, status, code, msg)
}

// pairDenyErr refuses a pairing request with the response pairFailure picks.
func pairDenyErr(w http.ResponseWriter, r *http.Request, err error) {
	status, code, msg := pairFailure(err)
	pairDeny(w, r, status, code, msg)
}

const notCAHolderMsg = "this machine is not a CA holder; pair with a machine that holds the group CA key"

// pairFailure maps pairing and trust errors to responses. Messages are fixed
// strings: they end up in the audit log and must never carry secrets.
func pairFailure(err error) (int, string, string) {
	switch {
	case errors.Is(err, pairing.ErrNoCode):
		return http.StatusForbidden, CodeForbidden, "no pairing code is open on this machine"
	case errors.Is(err, pairing.ErrExpired):
		return http.StatusForbidden, CodeForbidden, "the pairing code has expired"
	case errors.Is(err, pairing.ErrTooManyAttempts):
		return http.StatusForbidden, CodeForbidden, "too many pairing attempts; the pairing window is closed until a new code is made"
	case errors.Is(err, pairing.ErrBadConfirm):
		return http.StatusForbidden, CodeForbidden, "wrong pairing code, or the connection is being relayed"
	case errors.Is(err, pairing.ErrUnknownSession):
		return http.StatusForbidden, CodeForbidden, "unknown or expired pairing session"
	case errors.Is(err, pairing.ErrFingerprintMismatch):
		return http.StatusForbidden, CodeForbidden, "the pairing session was started with a different certificate"
	case errors.Is(err, trust.ErrNotCAHolder):
		return http.StatusForbidden, CodeForbidden, notCAHolderMsg
	}
	return http.StatusBadRequest, CodeBadRequest, "invalid pairing message"
}

// pairingAllowed refuses pairing on a machine without the CA key and for
// callers whose key is revoked.
func (s *Server) pairingAllowed(w http.ResponseWriter, r *http.Request, fp string) bool {
	if !s.Trust.IsCAHolder() {
		pairDeny(w, r, http.StatusForbidden, CodeForbidden, notCAHolderMsg)
		return false
	}
	for _, f := range s.Trust.Revocations().Fingerprints {
		if f == fp {
			pairDeny(w, r, http.StatusForbidden, CodeRevoked, "this machine's key has been revoked from the group")
			return false
		}
	}
	return true
}

func (s *Server) putPairName(session, name string) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if s.pairNames == nil {
		s.pairNames = map[string]string{}
	}
	s.pairNames[session] = name
}

func (s *Server) takePairName(session string) (string, bool) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	name, ok := s.pairNames[session]
	delete(s.pairNames, session)
	return name, ok
}

// handlePairStart answers the joiner's first PAKE message. The fingerprints
// bound into the exchange are the joiner's TLS client key and our own key.
func (s *Server) handlePairStart(w http.ResponseWriter, r *http.Request) {
	p := PeerFrom(r.Context())
	var req pairStartReq
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if !rpath.ValidName(name) {
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "name must be 2-63 letters, digits or '-', not starting with '-'")
		return
	}
	if len(req.MsgA) == 0 {
		pairDeny(w, r, http.StatusBadRequest, CodeBadRequest, "msg_a is required")
		return
	}
	if !s.pairingAllowed(w, r, p.FP) {
		return
	}
	if s.Peers != nil {
		if known, err := s.Peers.Resolve(name); err == nil && known.Fingerprint != "" && known.Fingerprint != p.FP {
			pairDeny(w, r, http.StatusConflict, CodeNameTaken, fmt.Sprintf(
				"%s already knows another machine (another key) named %q; if that PC was reinstalled, run `rc forget %s --yes` on %s first, or give this PC another \"name\" in config.json",
				s.Self.Name, name, name, s.Self.Name))
			return
		}
	}
	win := s.Pairing
	if win == nil {
		pairDenyErr(w, r, pairing.ErrNoCode)
		return
	}
	sid, msgB, err := win.Respond(req.MsgA, p.FP, s.Trust.Fingerprint())
	if err != nil {
		pairDenyErr(w, r, err)
		return
	}
	s.putPairName(sid, name)
	WriteJSON(w, http.StatusOK, pairStartResp{Session: sid, MsgB: msgB})
}

// handlePairFinish checks the joiner's key confirmation on this connection
// and only then signs the key of this connection's client certificate.
func (s *Server) handlePairFinish(w http.ResponseWriter, r *http.Request) {
	p := PeerFrom(r.Context())
	var req pairFinishReq
	if !decodeBody(w, r, &req) {
		return
	}
	if !s.pairingAllowed(w, r, p.FP) {
		return
	}
	win := s.Pairing
	if win == nil {
		pairDenyErr(w, r, pairing.ErrNoCode)
		return
	}
	name, named := s.takePairName(req.Session)
	hostConfirm, err := win.Confirm(req.Session, req.JoinerConfirm, p.FP, s.Trust.Fingerprint())
	if err != nil {
		pairDenyErr(w, r, err)
		return
	}
	if !named {
		pairDeny(w, r, http.StatusInternalServerError, CodeInternal, "pairing session has no machine name")
		return
	}
	noteAudit(r, "name", name)
	pub := r.TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey) // pairRoute checked
	cert, err := s.Trust.SignJoiner(pub, name)
	if err != nil {
		if errors.Is(err, trust.ErrNotCAHolder) {
			pairDenyErr(w, r, err)
		} else {
			pairDeny(w, r, http.StatusInternalServerError, CodeInternal, "could not sign the member certificate")
		}
		return
	}
	caCert := s.Trust.CACert()
	if caCert == nil {
		pairDeny(w, r, http.StatusInternalServerError, CodeInternal, "this machine left the group")
		return
	}
	if s.Peers != nil {
		if err := s.Peers.Upsert(peers.Peer{Name: name, Fingerprint: p.FP, LastSeen: time.Now().UTC()}); err != nil {
			pairDeny(w, r, http.StatusConflict, CodeExists, "could not register the machine: "+err.Error())
			return
		}
	}
	if s.OnPaired != nil && req.ListenPort > 0 && req.ListenPort <= 65535 {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			s.OnPaired(name, p.FP, net.JoinHostPort(host, strconv.Itoa(req.ListenPort)))
		}
	}
	WriteJSON(w, http.StatusOK, pairFinishResp{
		MemberCert:  cert.Raw,
		CACert:      caCert.Raw,
		Revocations: s.Trust.Revocations(),
		HostConfirm: hostConfirm,
	})
}

func (s *Server) handlePromote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CAKey []byte `json:"ca_key"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.CAKey) != ed25519.PrivateKeySize {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "ca_key must be an Ed25519 private key")
		return
	}
	if err := s.Trust.AcceptCAKey(ed25519.PrivateKey(req.CAKey)); err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
			return
		}
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, map[string]bool{"ca_holder": true})
}

func (s *Server) handleGetRevocations(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, s.Trust.Revocations())
}

func (s *Server) handlePushRevocations(w http.ResponseWriter, r *http.Request) {
	var rl trust.RevocationList
	if !decodeBody(w, r, &rl) {
		return
	}
	caCert := s.Trust.CACert()
	if caCert == nil {
		WriteError(w, http.StatusConflict, CodeNotMember, "this machine is not in a group")
		return
	}
	if err := rl.Verify(caCert); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	res, err := s.Trust.ApplyRevocations(rl)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
		return
	}
	noteAudit(r, "result", res.String())
	if res == trust.RevocationsMerged && s.Peers != nil {
		// The merged list is new to everyone, the pusher included; spread it
		// without holding up this reply. Gossip bounds each push.
		go Gossip(context.Background(), s.Trust, s.Peers.All())
	}
	WriteJSON(w, http.StatusOK, revocationsPushResp{
		Applied: res == trust.RevocationsAdopted || res == trust.RevocationsMerged,
		Result:  res.String(),
		Version: s.Trust.Revocations().Version,
	})
}

// Revocations fetches the peer's current revocation list.
func (c *Client) Revocations(ctx context.Context) (trust.RevocationList, error) {
	var rl trust.RevocationList
	err := c.Do(ctx, http.MethodGet, "/v1/trust/revocations", nil, &rl)
	return rl, err
}

// PushRevocations offers rl to the peer, which folds it into its own list
// (see trust.State.ApplyRevocations). It reports whether the peer's list
// changed.
func (c *Client) PushRevocations(ctx context.Context, rl trust.RevocationList) (bool, error) {
	var out revocationsPushResp
	err := c.Do(ctx, http.MethodPost, "/v1/trust/revocations", rl, &out)
	return out.Applied, err
}

// SyncRevocations runs on contact with a peer. When the peer's revocation
// version or digest differs from ours (two CA holders can diverge, even at the
// same version), it pulls the peer's list and folds it in with
// ApplyRevocations. If our list then holds fingerprints the peer's lacks, or
// is newer, it pushes ours back so a holder can merge; when the peer reports
// that its list changed, it pulls once more so both converge in one call.
// It returns the last local outcome; on trust.RevocationsMerged the caller
// should Gossip the new list to all peers.
func SyncRevocations(ctx context.Context, st *trust.State, c *Client) (trust.RevocationUpdate, error) {
	info, err := c.Info(ctx)
	if err != nil {
		return trust.RevocationsUnchanged, err
	}
	mine := st.Revocations()
	if info.RevocationVersion == mine.Version && info.RevocationDigest == mine.Digest() {
		return trust.RevocationsUnchanged, nil
	}
	theirs, err := c.Revocations(ctx)
	if err != nil {
		return trust.RevocationsUnchanged, err
	}
	res, err := st.ApplyRevocations(theirs)
	if err != nil {
		return res, err
	}
	mine = st.Revocations()
	if !lacksAny(theirs, mine) && mine.Version <= theirs.Version {
		return res, nil
	}
	changed, err := c.PushRevocations(ctx, mine)
	if err != nil || !changed {
		return res, err
	}
	// The peer adopted or merged our list; take its result back (a non-holder
	// adopts the holder's merge here instead of on the next contact).
	if theirs, err = c.Revocations(ctx); err != nil {
		return res, err
	}
	again, err := st.ApplyRevocations(theirs)
	if err != nil {
		return res, err
	}
	if again != trust.RevocationsUnchanged {
		res = again
	}
	return res, nil
}

// lacksAny reports whether a lacks a fingerprint that b has.
func lacksAny(a, b trust.RevocationList) bool {
	have := make(map[string]bool, len(a.Fingerprints))
	for _, f := range a.Fingerprints {
		have[f] = true
	}
	for _, f := range b.Fingerprints {
		if !have[f] {
			return true
		}
	}
	return false
}

// Gossip pushes this machine's revocation list to every peer with a known
// address, in parallel and best effort: unreachable peers are skipped after
// gossipTimeout and pick the list up later through SyncRevocations. Revoked
// peers and this machine itself are skipped.
func Gossip(ctx context.Context, st *trust.State, ps []peers.Peer) {
	rl := st.Revocations()
	skip := map[string]bool{st.Fingerprint(): true}
	for _, f := range rl.Fingerprints {
		skip[f] = true
	}
	var wg sync.WaitGroup
	for _, p := range ps {
		if p.Addr == "" || (p.Fingerprint != "" && skip[p.Fingerprint]) {
			continue
		}
		wg.Add(1)
		go func(addr string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, gossipTimeout)
			defer cancel()
			c := NewClient(st, addr)
			defer c.Close()
			_, _ = c.PushRevocations(ctx, rl)
		}(p.Addr)
	}
	wg.Wait()
}

// ErrWrongMachine means the server reached at a peer's address is a different
// machine (another key) than the one expected there.
var ErrWrongMachine = errors.New("peerapi: wrong machine at address")

// NewPinnedClient is NewClient that additionally insists the server is the
// machine with fingerprint fp; a different server fails the TLS handshake
// with an error wrapping ErrWrongMachine before any request is sent.
func NewPinnedClient(st *trust.State, addr, fp string) *Client {
	c := NewClient(st, addr)
	cfg := c.HTTP.Transport.(*http.Transport).TLSClientConfig
	member := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := member(cs); err != nil {
			return err
		}
		if got, err := leafFingerprint(cs); err != nil || got != fp {
			return fmt.Errorf("%w: machine at %s has fingerprint %s, want %s", ErrWrongMachine, addr, got, fp)
		}
		return nil
	}
	return c
}

// NewLivePinnedClient is NewPinnedClient with small HTTP/2 receive buffers
// (256 KiB per stream, 1 MiB per connection), for long-lived frame and input
// streams on their own connection. With the default 4 MiB window a slow link
// would buffer seconds of stale frames before the sender ever saw
// backpressure.
func NewLivePinnedClient(st *trust.State, addr, fp string) *Client {
	c := NewPinnedClient(st, addr, fp)
	c.HTTP.Transport.(*http.Transport).HTTP2 = &http.HTTP2Config{
		MaxReceiveBufferPerStream:     256 << 10,
		MaxReceiveBufferPerConnection: 1 << 20,
		SendPingTimeout:               15 * time.Second,
		PingTimeout:                   10 * time.Second,
	}
	return c
}

// Promote copies the group CA key to the member "to", making it a second CA
// holder. Only a CA holder can promote; the key travels only over mutual TLS
// to a current group member whose fingerprint is to.Fingerprint.
func Promote(ctx context.Context, st *trust.State, to peers.Peer) error {
	key, err := st.CAKey()
	if err != nil {
		return err
	}
	if to.Addr == "" || to.Fingerprint == "" {
		return errors.New("peerapi: promote needs the machine's address and fingerprint")
	}
	c := NewPinnedClient(st, to.Addr, to.Fingerprint)
	defer c.Close()
	return c.Do(ctx, http.MethodPost, "/v1/trust/promote", map[string][]byte{"ca_key": key}, nil)
}

// pairClient is the joiner's HTTP/2 client for one pairing exchange. The host
// cannot be verified as a group member yet; it is authenticated by the
// pairing code (the PAKE binds the fingerprint recorded on the first
// connection) and every later connection is pinned to that fingerprint.
type pairClient struct {
	base     string
	http     *http.Client
	hostFP   string
	hostCert *x509.Certificate

	mu    sync.Mutex
	first net.Conn // the pre-dialled connection, until the transport takes it
}

func dialPairing(ctx context.Context, st *trust.State, addr string) (*pairClient, error) {
	pc := &pairClient{base: "https://" + addr}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{"h2"},
		InsecureSkipVerify: true, // replaced by the PAKE and the pin below
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return currentCert(st), nil
		},
		VerifyConnection: func(cs tls.ConnectionState) error {
			fp, err := leafFingerprint(cs)
			if err != nil {
				return err
			}
			pc.mu.Lock()
			defer pc.mu.Unlock()
			if pc.hostFP != "" && fp != pc.hostFP {
				return errHostChanged
			}
			return nil
		},
	}
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: cfg}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	cs := conn.(*tls.Conn).ConnectionState()
	fp, err := leafFingerprint(cs)
	if err != nil {
		conn.Close()
		return nil, err
	}
	pc.mu.Lock()
	pc.hostFP, pc.hostCert, pc.first = fp, cs.PeerCertificates[0], conn
	pc.mu.Unlock()
	pc.http = &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		// One request per connection, so /finish runs on a new handshake that
		// VerifyConnection pins to the host that answered /start.
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 30 * time.Second,
		DialTLSContext: func(ctx context.Context, network, a string) (net.Conn, error) {
			pc.mu.Lock()
			c := pc.first
			pc.first = nil
			pc.mu.Unlock()
			if c != nil {
				return c, nil
			}
			return d.DialContext(ctx, network, a)
		},
	}}
	return pc, nil
}

func (pc *pairClient) close() {
	pc.mu.Lock()
	c := pc.first
	pc.first = nil
	pc.mu.Unlock()
	if c != nil {
		c.Close()
	}
	pc.http.CloseIdleConnections()
}

// post sends in as JSON to path and decodes the reply into out, refusing any
// reply that did not come from the host with fingerprint hostFP.
func (pc *pairClient) post(ctx context.Context, hostFP, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pc.base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := pc.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.TLS == nil {
		return errors.New("pairing: reply was not sent over TLS")
	}
	if fp, err := leafFingerprint(*resp.TLS); err != nil || fp != hostFP {
		return errHostChanged
	}
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

// Join pairs this machine with the CA holder at addr using its one-time code
// and installs the membership it issues. The host is returned so the caller
// can register it. Membership is accepted only after the host has proved it
// knows the code on connections pinned to the same host key.
func Join(ctx context.Context, st *trust.State, addr, name, code string) (peers.Peer, error) {
	return JoinAt(ctx, st, addr, name, code, 0)
}

// JoinAt is Join that also tells the host this machine's peer API port, so
// the host can reach it without discovery (it verifies the address first).
func JoinAt(ctx context.Context, st *trust.State, addr, name, code string, listenPort int) (peers.Peer, error) {
	pc, err := dialPairing(ctx, st, addr)
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: connect to %s: %w", addr, err)
	}
	defer pc.close()

	msgA, js, err := pairing.StartJoin(code, st.Fingerprint(), pc.hostFP)
	if err != nil {
		return peers.Peer{}, err
	}
	var start pairStartResp
	if err := pc.post(ctx, pc.hostFP, "/v1/pair/start", pairStartReq{Name: name, MsgA: msgA}, &start); err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: %w", err)
	}
	confirm, err := js.Finish(start.MsgB) // exactly once per session
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: invalid reply from host: %w", err)
	}
	var fin pairFinishResp
	if err := pc.post(ctx, js.HostFP(), "/v1/pair/finish", pairFinishReq{Session: start.Session, JoinerConfirm: confirm, ListenPort: listenPort}, &fin); err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: %w", err)
	}
	// Nothing the host sent is trusted until it proves it knows the code.
	if err := js.VerifyHost(fin.HostConfirm); err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: host did not prove the pairing code (impostor or relay): %w", err)
	}
	memberCert, err := x509.ParseCertificate(fin.MemberCert)
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: member certificate: %w", err)
	}
	caCert, err := x509.ParseCertificate(fin.CACert)
	if err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: CA certificate: %w", err)
	}
	if err := checkHost(pc.hostCert, caCert, fin.Revocations); err != nil {
		return peers.Peer{}, err
	}
	if err := st.AcceptMembership(memberCert, caCert, fin.Revocations); err != nil {
		return peers.Peer{}, fmt.Errorf("pairing: %w", err)
	}
	return peers.Peer{
		Name:        strings.ToLower(pc.hostCert.Subject.CommonName),
		Fingerprint: pc.hostFP,
		Addr:        addr,
	}, nil
}

// checkHost requires the admitting host to be an unrevoked member of the group
// it hands out.
func checkHost(hostCert, caCert *x509.Certificate, rl trust.RevocationList) error {
	if err := rl.Verify(caCert); err != nil {
		return fmt.Errorf("pairing: %w", err)
	}
	revoked := make(map[string]bool, len(rl.Fingerprints))
	for _, f := range rl.Fingerprints {
		revoked[f] = true
	}
	if hostCert.IsCA {
		return errors.New("pairing: host presented a CA certificate")
	}
	if err := identity.VerifyMember(hostCert, caCert, revoked); err != nil {
		return fmt.Errorf("pairing: host is not a member of the group it offers: %w", err)
	}
	return nil
}
