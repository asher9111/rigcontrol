package pairing

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestWindow() (*Window, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	return NewWindow(c.now), c
}

func TestNewCode_LengthAndAlphabet(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		c := NewCode()
		if len(c) != 8 {
			t.Fatalf("len = %d", len(c))
		}
		for _, r := range c {
			if !strings.ContainsRune(Alphabet, r) {
				t.Fatalf("char %q not in alphabet", r)
			}
		}
		seen[c] = true
	}
	if len(seen) < 190 {
		t.Fatalf("codes not random enough: %d distinct of 200", len(seen))
	}
}

func TestProofs_CaseAndSeparatorInsensitive(t *testing.T) {
	a := JoinerProof("abcd-2345", "j", "h")
	b := JoinerProof("ABCD 2345", "j", "h")
	c := JoinerProof("ABCD2345", "j", "h")
	if !bytes.Equal(a, b) || !bytes.Equal(a, c) {
		t.Fatal("joiner proofs differ for equivalent codes")
	}
	if !bytes.Equal(HostProof("abcd-2345", "h", "j"), HostProof("ABCD2345", "h", "j")) {
		t.Fatal("host proofs differ")
	}
	if bytes.Equal(JoinerProof("ABCD2345", "j", "h"), HostProof("ABCD2345", "h", "j")) {
		t.Fatal("joiner and host proofs must differ")
	}
}

func TestCheck_Success_ClosesWindow(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	got, err := w.Check(JoinerProof(strings.ToLower(code), "J", "H"), "J", "H")
	if err != nil || got != code {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := w.Check(JoinerProof(code, "J", "H"), "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("second use err = %v", err)
	}
}

func TestCheck_NoWindow(t *testing.T) {
	w, _ := newTestWindow()
	if _, err := w.Check([]byte("x"), "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("err = %v", err)
	}
}

func TestCheck_ThreeBadAttemptsClose(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	bad := JoinerProof("AAAAAAAA", "J", "H")
	for i := 0; i < 2; i++ {
		if _, err := w.Check(bad, "J", "H"); !errors.Is(err, ErrBadProof) {
			t.Fatalf("attempt %d err = %v", i+1, err)
		}
	}
	if _, err := w.Check(bad, "J", "H"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("3rd err = %v", err)
	}
	if _, err := w.Check(JoinerProof(code, "J", "H"), "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("after close err = %v", err)
	}
}

func TestCheck_Expired(t *testing.T) {
	w, c := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	c.t = c.t.Add(10*time.Minute + time.Second)
	if _, err := w.Check(JoinerProof(code, "J", "H"), "J", "H"); !errors.Is(err, ErrExpired) {
		t.Fatalf("err = %v", err)
	}
	if _, err := w.Check(JoinerProof(code, "J", "H"), "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("after expiry err = %v", err)
	}
}

func TestCheck_SwappedFingerprintsFail(t *testing.T) {
	// A relay terminates TLS on both sides, so each side sees a different
	// peer fingerprint than the other side saw; the proof cannot match.
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	proof := JoinerProof(code, "JOINER", "RELAY")
	if _, err := w.Check(proof, "RELAYJ", "HOST"); !errors.Is(err, ErrBadProof) {
		t.Fatalf("err = %v", err)
	}
	if _, err := w.Check(JoinerProof(code, "H", "J"), "J", "H"); !errors.Is(err, ErrBadProof) {
		t.Fatalf("swapped err = %v", err)
	}
}

func TestOpen_ReplacesPreviousWindow(t *testing.T) {
	w, _ := newTestWindow()
	old := w.Open(10*time.Minute, 3)
	nw := w.Open(10*time.Minute, 3)
	if old == nw {
		t.Skip("astronomically unlikely code collision")
	}
	if _, err := w.Check(JoinerProof(old, "J", "H"), "J", "H"); !errors.Is(err, ErrBadProof) {
		t.Fatalf("old code err = %v", err)
	}
	if _, err := w.Check(JoinerProof(nw, "J", "H"), "J", "H"); err != nil {
		t.Fatalf("new code err = %v", err)
	}
}

func TestCheck_ConcurrentOnlyOneSucceeds(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	proof := JoinerProof(code, "J", "H")
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.Check(proof, "J", "H"); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("successes = %d", ok)
	}
}
