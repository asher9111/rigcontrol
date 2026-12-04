package service

import (
	"net/http"
	"testing"
	"time"
)

// The peer server reaps idle connections and slow headers, but never cuts
// off a long request or response (follow streams, multi-GB file reads).
func TestPeerHTTPServer_Timeouts(t *testing.T) {
	s := newPeerHTTPServer(http.NewServeMux(), nil)
	if s.IdleTimeout != 120*time.Second || s.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("idle %v, read header %v", s.IdleTimeout, s.ReadHeaderTimeout)
	}
	if s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Fatalf("read %v / write %v timeouts would cut long streams", s.ReadTimeout, s.WriteTimeout)
	}
}
