// Package pairing implements one-time pairing codes and the mutual HMAC
// proofs exchanged while joining a household group. The fingerprints bound
// into each proof are the ones each side saw on the TLS connection, so a
// relay in the middle produces mismatched proofs.
package pairing

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"time"
)

// Alphabet omits visually ambiguous characters (0, 1, I, L, O).
const Alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

const codeLen = 8

var (
	ErrNoCode          = errors.New("pairing: no open pairing code")
	ErrExpired         = errors.New("pairing: code expired")
	ErrBadProof        = errors.New("pairing: bad proof")
	ErrTooManyAttempts = errors.New("pairing: too many attempts")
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

func mac(code, msg string) []byte {
	m := hmac.New(sha256.New, []byte(normalize(code)))
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// JoinerProof is HMAC-SHA256(code, "rc-pair-v1|joiner|"+joinerFP+"|"+hostFP).
func JoinerProof(code, joinerFP, hostFP string) []byte {
	return mac(code, "rc-pair-v1|joiner|"+joinerFP+"|"+hostFP)
}

// HostProof is HMAC-SHA256(code, "rc-pair-v1|host|"+hostFP+"|"+joinerFP).
func HostProof(code, hostFP, joinerFP string) []byte {
	return mac(code, "rc-pair-v1|host|"+hostFP+"|"+joinerFP)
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
}

// NewWindow returns a closed Window using now as its clock.
func NewWindow(now func() time.Time) *Window {
	return &Window{now: now}
}

// Open generates a fresh code valid for ttl and allowing maxAttempts failed
// checks. It replaces any previously open window.
func (w *Window) Open(ttl time.Duration, maxAttempts int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.open = true
	w.code = NewCode()
	w.deadline = w.now().Add(ttl)
	w.attempts = 0
	w.max = maxAttempts
	return w.code
}

// Check verifies the joiner's proof against the open code. Success, expiry
// and the final failed attempt all close the window.
func (w *Window) Check(proof []byte, joinerFP, hostFP string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.open {
		return "", ErrNoCode
	}
	if w.now().After(w.deadline) {
		w.close()
		return "", ErrExpired
	}
	if hmac.Equal(proof, JoinerProof(w.code, joinerFP, hostFP)) {
		code := w.code
		w.close()
		return code, nil
	}
	w.attempts++
	if w.attempts >= w.max {
		w.close()
		return "", ErrTooManyAttempts
	}
	return "", ErrBadProof
}

func (w *Window) close() {
	w.open = false
	w.code = ""
}
