package pairing

import (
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

// attempt runs a full exchange with the given joiner-side code and fingerprints
// (jJ/jH as the joiner saw them, hJ/hH as the host saw them).
func attempt(w *Window, code, jJ, jH, hJ, hH string) (hostTag []byte, js *JoinSession, err error) {
	msgA, js, err := StartJoin(code, jJ, jH)
	if err != nil {
		return nil, nil, err
	}
	sid, msgB, err := w.Respond(msgA, hJ, hH)
	if err != nil {
		return nil, js, err
	}
	jc, err := js.Finish(msgB)
	if err != nil {
		return nil, js, err
	}
	hostTag, err = w.Confirm(sid, jc, hJ, hH)
	return hostTag, js, err
}

func TestAlphabet(t *testing.T) {
	if len(Alphabet) != 31 {
		t.Fatalf("len = %d", len(Alphabet))
	}
	if strings.ContainsAny(Alphabet, "01ILO") {
		t.Fatal("ambiguous characters present")
	}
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

func TestRoundTrip_Success_ClosesWindow(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	// Human-typed form: lower case with a dash.
	typed := strings.ToLower(code[:4]) + "-" + code[4:]
	ht, js, err := attempt(w, typed, "J", "H", "J", "H")
	if err != nil {
		t.Fatal(err)
	}
	if err := js.VerifyHost(ht); err != nil {
		t.Fatalf("VerifyHost: %v", err)
	}
	if _, _, err := attempt(w, code, "J", "H", "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("after success err = %v", err)
	}
	if _, err := w.Confirm("x", nil, "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("Confirm after success err = %v", err)
	}
}

func TestWrongCode_FailsConfirm(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	wrong := "AAAAAAAA"
	if code == wrong {
		wrong = "BBBBBBBB"
	}
	ht, js, err := attempt(w, wrong, "J", "H", "J", "H")
	if !errors.Is(err, ErrBadConfirm) {
		t.Fatalf("err = %v", err)
	}
	if ht != nil {
		t.Fatal("host tag leaked on wrong code")
	}
	if err := js.VerifyHost([]byte("garbage")); err == nil {
		t.Fatal("joiner accepted bogus host tag")
	}
	// Window stays open for the real code.
	if _, _, err := attempt(w, code, "J", "H", "J", "H"); err != nil {
		t.Fatalf("correct code after one wrong: %v", err)
	}
}

func TestSwappedFingerprintsFail(t *testing.T) {
	// A relay terminates TLS on both sides, so each side saw a different
	// fingerprint for its peer.
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	if _, _, err := attempt(w, code, "J", "RELAY", "RELAY", "H"); !errors.Is(err, ErrBadConfirm) {
		t.Fatalf("relay err = %v", err)
	}
	if _, _, err := attempt(w, code, "J", "H", "H", "J"); !errors.Is(err, ErrBadConfirm) {
		t.Fatalf("swapped err = %v", err)
	}
}

func TestThreeRespondsThenTooMany(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	for i := 0; i < 3; i++ {
		msgA, _, _ := StartJoin("AAAAAAAA", "J", "H")
		if _, _, err := w.Respond(msgA, "J", "H"); err != nil {
			t.Fatalf("respond %d: %v", i+1, err)
		}
	}
	msgA, _, _ := StartJoin(code, "J", "H")
	if _, _, err := w.Respond(msgA, "J", "H"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("4th err = %v", err)
	}
}

func TestRespond_NoWindow(t *testing.T) {
	w, _ := newTestWindow()
	msgA, _, _ := StartJoin("AAAAAAAA", "J", "H")
	if _, _, err := w.Respond(msgA, "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("err = %v", err)
	}
}

func TestRespond_BadMessage(t *testing.T) {
	w, _ := newTestWindow()
	w.Open(10*time.Minute, 3)
	if _, _, err := w.Respond([]byte("short"), "J", "H"); err == nil {
		t.Fatal("expected error for malformed msgA")
	}
}

func TestExpired(t *testing.T) {
	w, c := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	msgA, js, _ := StartJoin(code, "J", "H")
	sid, msgB, err := w.Respond(msgA, "J", "H")
	if err != nil {
		t.Fatal(err)
	}
	jc, _ := js.Finish(msgB)
	c.t = c.t.Add(10*time.Minute + time.Second)
	if _, err := w.Confirm(sid, jc, "J", "H"); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("Confirm after expiry err = %v", err)
	}
	w2, c2 := newTestWindow()
	code = w2.Open(10*time.Minute, 3)
	c2.t = c2.t.Add(10*time.Minute + time.Second)
	if _, _, err := attempt(w2, code, "J", "H", "J", "H"); !errors.Is(err, ErrExpired) {
		t.Fatalf("Respond after expiry err = %v", err)
	}
	if _, _, err := attempt(w2, code, "J", "H", "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("second err = %v", err)
	}
}

func TestConfirm_UnknownSession(t *testing.T) {
	w, _ := newTestWindow()
	w.Open(10*time.Minute, 3)
	if _, err := w.Confirm("nope", []byte("x"), "J", "H"); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpen_ReplacesPreviousWindow(t *testing.T) {
	w, _ := newTestWindow()
	old := w.Open(10*time.Minute, 3)
	nw := w.Open(10*time.Minute, 3)
	if old == nw {
		t.Skip("astronomically unlikely code collision")
	}
	if _, _, err := attempt(w, old, "J", "H", "J", "H"); !errors.Is(err, ErrBadConfirm) {
		t.Fatalf("old code err = %v", err)
	}
	if _, _, err := attempt(w, nw, "J", "H", "J", "H"); err != nil {
		t.Fatalf("new code err = %v", err)
	}
}

func TestConcurrentRespond_AtMostMaxSessions(t *testing.T) {
	w, _ := newTestWindow()
	w.Open(10*time.Minute, 3)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msgA, _, _ := StartJoin("AAAAAAAA", "J", "H")
			if _, _, err := w.Respond(msgA, "J", "H"); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 3 {
		t.Fatalf("sessions = %d, want 3", ok)
	}
}

func TestConfirm_FingerprintMismatch(t *testing.T) {
	for _, tc := range []struct{ name, jFP, hFP string }{
		{"joinerFP", "RELAY", "H"},
		{"hostFP", "J", "RELAY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := newTestWindow()
			code := w.Open(10*time.Minute, 3)
			msgA, js, _ := StartJoin(code, "J", "H")
			sid, msgB, err := w.Respond(msgA, "J", "H")
			if err != nil {
				t.Fatal(err)
			}
			jc, _ := js.Finish(msgB)
			if js.HostFP() != "H" {
				t.Fatalf("HostFP = %q", js.HostFP())
			}
			if _, err := w.Confirm(sid, jc, tc.jFP, tc.hFP); !errors.Is(err, ErrFingerprintMismatch) {
				t.Fatalf("err = %v", err)
			}
			// Session is consumed: the genuine joiner cannot reuse it either.
			if _, err := w.Confirm(sid, jc, "J", "H"); !errors.Is(err, ErrUnknownSession) {
				t.Fatalf("retry err = %v", err)
			}
		})
	}
}

func TestClose_EndsWindowAndSessions(t *testing.T) {
	w, _ := newTestWindow()
	code := w.Open(10*time.Minute, 3)
	msgA, js, _ := StartJoin(code, "J", "H")
	sid, msgB, err := w.Respond(msgA, "J", "H")
	if err != nil {
		t.Fatal(err)
	}
	jc, _ := js.Finish(msgB)
	w.Close()
	if _, err := w.Confirm(sid, jc, "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("Confirm after Close err = %v", err)
	}
	if _, _, err := attempt(w, code, "J", "H", "J", "H"); !errors.Is(err, ErrNoCode) {
		t.Fatalf("Respond after Close err = %v", err)
	}
	w.Close() // idempotent
}
