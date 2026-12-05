package localapi

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peers"
)

// isLiveStream reports whether path (a peer API path) is a long-lived stream
// that gets its own low-buffer connection.
func isLiveStream(path string) bool {
	return path == "/v1/screen/stream" || path == "/v1/input/stream"
}

// handleMachine serves /m/{machine}/v1/...: this node's peer API in-process
// for its own name, otherwise a reverse proxy to the machine's registered
// address over mutual TLS pinned to its registered fingerprint.
func (a *API) handleMachine(w http.ResponseWriter, r *http.Request) {
	machine := r.PathValue("machine")
	// Work on the escaped path so encoded characters reach the peer as sent.
	seg := strings.SplitN(strings.TrimPrefix(r.URL.EscapedPath(), "/m/"), "/", 2)
	if len(seg) != 2 || !strings.HasPrefix(seg[1], "v1/") {
		peerapi.WriteError(w, http.StatusNotFound, peerapi.CodeNotFound, "expected /m/{machine}/v1/...")
		return
	}
	rawRest := "/" + seg[1]
	rest, err := url.PathUnescape(rawRest)
	if err != nil {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "invalid path escape")
		return
	}

	if a.isSelf(machine) {
		r2 := r.Clone(r.Context())
		r2.URL.Path, r2.URL.RawPath = rest, ""
		if rawRest != rest {
			r2.URL.RawPath = rawRest
		}
		r2.RequestURI = ""
		a.o.Server.ServeLocal(w, r2, peerapi.Peer{Name: caller(r)})
		return
	}

	p, err := a.o.Peers.Resolve(machine)
	if err != nil {
		if errors.Is(err, peers.ErrUnknownMachine) {
			peerapi.WriteError(w, http.StatusNotFound, CodeUnknownMachine, "unknown machine: "+machine)
			return
		}
		peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, err.Error())
		return
	}
	if p.Addr == "" || p.Fingerprint == "" {
		peerapi.WriteError(w, http.StatusBadGateway, CodeUnreachable,
			"no known address for "+machine+" (use rc add <ip> where discovery cannot see it)")
		return
	}
	getClient := a.o.Pool.Client
	if isLiveStream(rest) {
		getClient = a.o.Pool.LiveClient
	}
	c, err := getClient(p.Fingerprint, p.Addr)
	if err != nil {
		if errors.Is(err, ErrPoolClosed) {
			peerapi.WriteError(w, http.StatusServiceUnavailable, peerapi.CodeUnavailable, "node is shutting down")
			return
		}
		writePeerError(w, p.Name, err)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "https"
			pr.Out.URL.Host = p.Addr
			pr.Out.URL.Path, pr.Out.URL.RawPath = rest, ""
			if rawRest != rest {
				pr.Out.URL.RawPath = rawRest
			}
			pr.Out.Host = ""
		},
		Transport:     c.HTTP.Transport,
		FlushInterval: -1, // stream progress and output as it arrives
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return // the CLI went away
			}
			writePeerError(w, p.Name, err)
		},
	}
	rp.ServeHTTP(w, r)
}
