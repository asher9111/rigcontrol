// Package pairing implements one-time pairing codes and a CPace PAKE with
// key confirmation, used while joining a household group. The low-entropy code
// never yields an offline-guessable transcript: each online guess costs one of
// the window's attempts. The fingerprints bound into the PAKE context and the
// confirmation tags are the ones each side saw on the TLS connection, so a
// relay in the middle derives mismatched keys.
package pairing

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"filippo.io/cpace"
)

// Alphabet omits visually ambiguous characters (0, 1, I, L, O).
const Alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

const codeLen = 8

var (
	ErrNoCode          = errors.New("pairing: no open pairing code")
	ErrExpired         = errors.New("pairing: code expired")
	ErrBadProof        = errors.New("pairing: bad proof")
	ErrTooManyAttempts = errors.New("pairing: too many attempts")
	ErrBadConfirm      = errors.New("pairing: bad confirmation")
	ErrUnknownSession  = errors.New("pairing: unknown or expired session")

	ErrFingerprintMismatch = errors.New("pairing: fingerprint differs from the one the session was started with")
)

// NewCode returns a random 8-character code drawn uniformly from Alphabet.
func NewCode() string {
	// Largest multiple of len(Alphabet) that fits in a byte; bytes at or
	// above it are rejected to avoid modulo bias.
	const limit = 256 - 256%len(Alphabet)
	out := make([]byte, 0, codeLen)
	buf := make([]byte, 16)
	for len(out) < codeLen {
		if _, err := rand.Read(buf); err != nil {
			panic("pairing: crypto/rand failed: " + err.Error())
		}
		for _, b := range buf {
			if int(b) >= limit {
				continue
			}
			out = append(out, Alphabet[int(b)%len(Alphabet)])
			if len(out) == codeLen {
				break
			}
		}
	}
	return string(out)
}

// normalize upper-cases a code and strips spaces and dashes.
func normalize(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, strings.ToUpper(code))
}

const label = "rc-pair-v1"

func tag(key []byte, role, first, second string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(label + "|" + role + "|" + first + "|" + second))
	return m.Sum(nil)
}

func joinerTag(key []byte, joinerFP, hostFP string) []byte {
	return tag(key, "joiner", joinerFP, hostFP)
}

func hostTag(key []byte, joinerFP, hostFP string) []byte {
	return tag(key, "host", hostFP, joinerFP)
}

func ctxInfo(joinerFP, hostFP string) *cpace.ContextInfo {
	return cpace.NewContextInfo(joinerFP, hostFP, []byte(label))
}

// JoinSession is the joiner's side of one pairing exchange.
type JoinSession struct {
	state    *cpace.State
	key      []byte
	joinerFP string
	hostFP   string
}

// StartJoin begins the PAKE. msgA goes to the host; joinerFP and hostFP are
// the fingerprints this side saw on the TLS connection.
func StartJoin(code, joinerFP, hostFP string) ([]byte, *JoinSession, error) {
	msgA, st, err := cpace.Start(normalize(code), ctxInfo(joinerFP, hostFP))
	if err != nil {
		return nil, nil, err
	}
	return msgA, &JoinSession{state: st, joinerFP: joinerFP, hostFP: hostFP}, nil
}

// HostFP returns the host fingerprint this session was started with. The
// caller must check that the /finish connection shows the same host
// fingerprint (and use the same one for Finish and VerifyHost).
func (js *JoinSession) HostFP() string { return js.hostFP }

// Finish consumes the host's msgB and returns the joiner's confirmation tag.
// The host fingerprint seen on the connection that carried msgB must equal
// the one passed to StartJoin, and the same one must be used for the request
// that delivers the tag.
func (js *JoinSession) Finish(msgB []byte) ([]byte, error) {
	key, err := js.state.Finish(msgB)
	if err != nil {
		return nil, err
	}
	js.key = key
	return joinerTag(key, js.joinerFP, js.hostFP), nil
}

// VerifyHost checks the host's confirmation tag. The caller must have
// confirmed that the connection delivering hostConfirm shows HostFP().
func (js *JoinSession) VerifyHost(hostConfirm []byte) error {
	if js.key == nil {
		return errors.New("pairing: Finish not called")
	}
	if !hmac.Equal(hostConfirm, hostTag(js.key, js.joinerFP, js.hostFP)) {
		return ErrBadConfirm
	}
	return nil
}

type session struct {
	key      []byte
	joinerFP string
	hostFP   string
}

// Window holds at most one open pairing code. It is safe for concurrent use.
type Window struct {
	now func() time.Time

	mu       sync.Mutex
	open     bool
	code     string
	deadline time.Time
	attempts int
	max      int
	sessions map[string]*session
}

// NewWindow returns a closed Window using now as its clock.
func NewWindow(now func() time.Time) *Window {
	return &Window{now: now}
}

// Open generates a fresh code valid for ttl and allowing maxAttempts Respond
// calls. It replaces any previously open window.
func (w *Window) Open(ttl time.Duration, maxAttempts int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.open = true
	w.code = NewCode()
	w.deadline = w.now().Add(ttl)
	w.attempts = 0
	w.max = maxAttempts
	w.sessions = map[string]*session{}
	return w.code
}

// live reports whether the window is open and unexpired, closing it on expiry.
func (w *Window) live() error {
	if !w.open {
		return ErrNoCode
	}
	if w.now().After(w.deadline) {
		w.close()
		return ErrExpired
	}
	return nil
}

// Respond processes the joiner's msgA. Each call consumes one attempt, so at
// most maxAttempts online guesses are possible per window.
func (w *Window) Respond(msgA []byte, joinerFP, hostFP string) (string, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.live(); err != nil {
		return "", nil, err
	}
	if w.attempts >= w.max {
		return "", nil, ErrTooManyAttempts
	}
	w.attempts++
	msgB, key, err := cpace.Exchange(w.code, ctxInfo(joinerFP, hostFP), msgA)
	if err != nil {
		return "", nil, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic("pairing: crypto/rand failed: " + err.Error())
	}
	sid := hex.EncodeToString(id[:])
	w.sessions[sid] = &session{key: key, joinerFP: joinerFP, hostFP: hostFP}
	return sid, msgB, nil
}

// Confirm verifies the joiner's tag for a session. joinerFP and hostFP are
// the fingerprints seen on the connection carrying this request; they must
// equal those seen by Respond, otherwise ErrFingerprintMismatch is returned.
// On success it closes the window and returns the host's tag. Any failure
// discards the session.
func (w *Window) Confirm(sessionID string, joinerConfirm []byte, joinerFP, hostFP string) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.live(); err != nil {
		if errors.Is(err, ErrExpired) {
			return nil, ErrUnknownSession
		}
		return nil, err
	}
	s, ok := w.sessions[sessionID]
	if !ok {
		return nil, ErrUnknownSession
	}
	delete(w.sessions, sessionID) // a session gets exactly one confirmation try
	if s.joinerFP != joinerFP || s.hostFP != hostFP {
		return nil, ErrFingerprintMismatch
	}
	if !hmac.Equal(joinerConfirm, joinerTag(s.key, s.joinerFP, s.hostFP)) {
		return nil, ErrBadConfirm
	}
	out := hostTag(s.key, s.joinerFP, s.hostFP)
	w.close()
	return out, nil
}

// Close ends any open window and its sessions (e.g. after the group changed,
// so a code handed out under the old CA admits no one). Safe to call when
// nothing is open.
func (w *Window) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.close()
}

func (w *Window) close() {
	w.open = false
	w.code = ""
	w.sessions = nil
}
