package peerapi

import (
	"context"
	"net/http"
)

type localPeerKey struct{}

// ServeLocal serves r through the peer API routes in-process on behalf of a
// local caller (the node's own control pipe), who is treated as a member and
// identified as p in PeerFrom and the audit log. The marker is a context value
// only this function sets, so no network request can claim it. Pairing routes
// still require a TLS client certificate and refuse local calls.
func (s *Server) ServeLocal(w http.ResponseWriter, r *http.Request, p Peer) {
	s.Mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), localPeerKey{}, p)))
}

// localPeer returns the caller set by ServeLocal, if any.
func localPeer(r *http.Request) (Peer, bool) {
	p, ok := r.Context().Value(localPeerKey{}).(Peer)
	return p, ok
}
