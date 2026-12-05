package localapi

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"rigcontrol/internal/discovery"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/trust"
)

// Easy pairing (spec 7.2): /local/nearby lists RigControl PCs on the network
// that are not in this PC's group; /local/pair/join asks one of them to let
// this PC in; the host's owner sees the request in /local/pair/requests and
// answers it with .../allow or .../deny.

// allowTimeout bounds how long Allow waits for the joiner to be sent its
// membership.
const allowTimeout = 30 * time.Second

func (a *API) registerPair() {
	a.mux.HandleFunc("GET /local/nearby", a.handleNearby)
	a.mux.Handle("POST /local/pair/join", a.audited(a.handlePairJoin))
	// Polled by the viewer, so not audited; the peer API audits each request.
	a.mux.HandleFunc("GET /local/pair/requests", a.handlePairRequests)
	a.mux.Handle("POST /local/pair/requests/{id}/allow", a.audited(a.handlePairAllow))
	a.mux.Handle("POST /local/pair/requests/{id}/deny", a.audited(a.handlePairDeny))
}

// Nearby is one row of /local/nearby: a RigControl PC seen by discovery that
// is not in this PC's group. Group and CAHolder are its own (signed) claims.
type Nearby struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	Addr        string `json:"addr"`
	Version     string `json:"version"`
	Group       string `json:"group"`     // its group CA fingerprint; "" when it is in no group
	CAHolder    bool   `json:"ca_holder"` // it holds its group's CA key (can let PCs in)
	// Main and MainFingerprint name the PC of its group that holds the CA
	// key, when one was seen (itself when CAHolder): join requests go there.
	Main            string    `json:"main,omitempty"`
	MainFingerprint string    `json:"main_fingerprint,omitempty"`
	LastSeen        time.Time `json:"last_seen"`
}

// inNoGroup reports whether a beacon comes from a PC in no group: it claims
// none and its certificate is self-signed. Older nodes (no Group field) only
// announce while in a group, and their certificates are CA-issued.
func inNoGroup(b discovery.Beacon) bool {
	if b.Group != "" {
		return false
	}
	c, err := x509.ParseCertificate(b.Cert)
	return err == nil && c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil
}

// nearby lists the sightings that are not in this PC's group, by name.
func (a *API) nearby() []Nearby {
	a.mu.Lock()
	seen := make(map[string]sighting, len(a.seen))
	for fp, s := range a.seen {
		seen[fp] = s
	}
	a.mu.Unlock()
	selfFP, mine := a.o.Trust.Fingerprint(), a.o.Trust.GroupFingerprint()
	// The CA holder seen most recently for each group.
	main := map[string]sighting{}
	for _, s := range seen {
		if s.b.Group != "" && s.b.CA && s.at.After(main[s.b.Group].at) {
			main[s.b.Group] = s
		}
	}
	out := []Nearby{}
	for fp, s := range seen {
		// Members of this group are left out, also when the sighting predates
		// the join (registered: admitted since).
		if fp == selfFP || s.member || (mine != "" && s.b.Group == mine) || a.isMemberFP(fp) || time.Since(s.at) > sightingKeep {
			continue
		}
		n := Nearby{
			Name: strings.ToLower(s.b.Name), Fingerprint: fp, Addr: s.addr, Version: s.b.Version,
			Group: s.b.Group, CAHolder: s.b.Group != "" && s.b.CA, LastSeen: s.at.UTC(),
		}
		if m, ok := main[s.b.Group]; ok && s.b.Group != "" {
			n.Main, n.MainFingerprint = strings.ToLower(m.b.Name), m.b.Fingerprint
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Fingerprint < out[j].Fingerprint
	})
	return out
}

func (a *API) handleNearby(w http.ResponseWriter, r *http.Request) {
	if a.o.Query != nil {
		for _, f := range a.o.Query(r.Context()) {
			a.record(f.Beacon, net.JoinHostPort(f.From.String(), strconv.Itoa(f.Beacon.Port)), f.Member)
		}
	}
	peerapi.WriteJSON(w, http.StatusOK, a.nearby())
}

// joinTarget picks the nearby PC to ask: the one with fingerprint fp, else
// the one named (or at the address) machine. A PC whose group's CA holder
// was seen is replaced by that CA holder: only it can let PCs in.
func (a *API) joinTarget(w http.ResponseWriter, machine, fp string) (Nearby, bool) {
	rows := a.nearby()
	var hits []Nearby
	for _, n := range rows {
		host, _, _ := net.SplitHostPort(n.Addr)
		switch {
		case fp != "":
			if n.Fingerprint == fp {
				hits = append(hits, n)
			}
		case strings.EqualFold(n.Name, machine) || n.Addr == machine || host == machine:
			hits = append(hits, n)
		}
	}
	what := fp
	if what == "" {
		what = machine
	}
	switch {
	case len(hits) == 0:
		if (fp == "" && a.isMemberName(machine)) || (fp != "" && a.isMemberFP(fp)) {
			peerapi.WriteError(w, http.StatusConflict, peerapi.CodeAlreadyMember, what+" is already in this PC's group")
			return Nearby{}, false
		}
		peerapi.WriteError(w, http.StatusNotFound, CodeUnknownMachine,
			"no RigControl PC "+strconv.Quote(what)+" was found on the network (is it on, on the same network, and running RigControl?)")
		return Nearby{}, false
	case len(hits) > 1:
		peerapi.WriteError(w, http.StatusConflict, CodeAmbiguous,
			"several PCs on the network are called "+strconv.Quote(what)+"; ask by fingerprint instead")
		return Nearby{}, false
	}
	t := hits[0]
	if t.MainFingerprint != "" && t.MainFingerprint != t.Fingerprint {
		for _, n := range rows {
			if n.Fingerprint == t.MainFingerprint {
				return n, true
			}
		}
	}
	return t, true
}

func (a *API) isMemberName(machine string) bool {
	if !a.o.Trust.IsMember() {
		return false
	}
	_, err := a.o.Peers.Resolve(machine)
	return err == nil
}

func (a *API) isMemberFP(fp string) bool {
	_, ok := a.registered(fp)
	return ok && a.o.Trust.IsMember()
}

// pairJoinEvent is one line of /local/pair/join's response stream.
type pairJoinEvent struct {
	// The first line: the request is waiting on Host for the owner.
	ID      string    `json:"id,omitempty"`
	Code    string    `json:"code,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	Host    string    `json:"host,omitempty"`
	// The last line: "allowed", "denied", "expired", "replaced" or "error".
	Outcome string       `json:"outcome,omitempty"`
	Group   *groupStatus `json:"group,omitempty"`
	Machine *Machine     `json:"machine,omitempty"` // allowed: the host as now registered
	Warning string       `json:"warning,omitempty"`
	Error   *errorDetail `json:"error,omitempty"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// handlePairJoin asks a nearby PC to let this PC in and streams the events
// (newline-delimited JSON): first the code to compare, then the outcome. On
// "allowed" the membership is stored as `rc group join` stores it. Ending
// the request (the caller going away) withdraws the join request.
func (a *API) handlePairJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Machine     string `json:"machine"`
		Fingerprint string `json:"fingerprint"`
		Force       bool   `json:"force"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Machine, req.Fingerprint = strings.TrimSpace(req.Machine), strings.TrimSpace(req.Fingerprint)
	if req.Machine == "" && req.Fingerprint == "" {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "machine or fingerprint is required")
		return
	}
	if a.o.Trust.IsCAHolder() && !req.Force {
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeExists,
			"this machine holds the CA key of its own group; joining another group discards it (force to proceed)")
		return
	}
	t, ok := a.joinTarget(w, req.Machine, req.Fingerprint)
	if !ok {
		return
	}
	auditNote(r, "host", t.Name)
	auditNote(r, "host_fingerprint", t.Fingerprint)
	ctx, cancel := context.WithTimeout(r.Context(), pairing.RequestTTL+time.Minute)
	defer cancel()
	started := false
	send := func(ev pairJoinEvent) {
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
		}
		_ = json.NewEncoder(w).Encode(ev)
		_ = http.NewResponseController(w).Flush()
	}
	host, err := peerapi.RequestJoin(ctx, a.o.Trust, t.Addr, t.Fingerprint, a.o.Name, a.listenPort(), func(p peerapi.PairPending) {
		send(pairJoinEvent{ID: p.ID, Code: p.Code, Expires: p.Expires, Host: t.Name})
	})
	if err != nil {
		outcome := "error"
		switch {
		case errors.Is(err, peerapi.ErrJoinDenied):
			outcome = string(pairing.Denied)
		case errors.Is(err, peerapi.ErrJoinExpired):
			outcome = string(pairing.Expired)
		case errors.Is(err, peerapi.ErrJoinReplaced):
			outcome = string(pairing.Replaced)
		case r.Context().Err() != nil:
			auditNote(r, "outcome", "cancelled")
			return // the caller went away
		}
		auditNote(r, "outcome", outcome)
		if outcome != "error" {
			send(pairJoinEvent{Outcome: outcome, Host: t.Name})
			return
		}
		if !started {
			writeJoinError(w, t.Name, err)
			return
		}
		_, code, msg := joinErrorParts(t.Name, err)
		send(pairJoinEvent{Outcome: "error", Error: &errorDetail{Code: code, Message: msg}})
		return
	}
	auditNote(r, "outcome", string(pairing.Allowed))
	a.trustChanged()
	// The host is reachable at the address the request went to.
	host.Addr, host.LastSeen = t.Addr, time.Now().UTC()
	ev := pairJoinEvent{Outcome: string(pairing.Allowed), Host: t.Name}
	if err := a.o.Peers.Upsert(host); err != nil {
		ev.Warning = "joined, but the host could not be registered: " + err.Error() +
			" (if " + host.Name + " was reinstalled, run `rc forget " + host.Name + " --yes`, then `rc add " + t.Addr + "`)"
	}
	g := a.self().Group
	ev.Group = &g
	if p, ok := a.registered(host.Fingerprint); ok {
		ev.Machine = &Machine{Name: p.Name, Alias: p.Alias, Fingerprint: p.Fingerprint, Addr: p.Addr, Online: true, Member: true, LastSeen: &host.LastSeen}
	}
	send(ev)
}

// joinErrorParts maps a failed join request like handleJoin does.
func joinErrorParts(host string, err error) (int, string, string) {
	var pe *peerapi.Error
	switch {
	case errors.As(err, &pe):
		return pe.Status, pe.Code, pe.Message
	case errors.Is(err, peerapi.ErrWrongMachine):
		return http.StatusBadGateway, CodeWrongMachine,
			"the PC at " + host + "'s address is a different machine than the one discovery announced: " + err.Error()
	case peerapi.IsUnreachable(err):
		return http.StatusBadGateway, CodeUnreachable, host + " is unreachable: " + err.Error()
	}
	return http.StatusForbidden, peerapi.CodeForbidden, err.Error()
}

func writeJoinError(w http.ResponseWriter, host string, err error) {
	status, code, msg := joinErrorParts(host, err)
	peerapi.WriteError(w, status, code, msg)
}

func (a *API) handlePairRequests(w http.ResponseWriter, r *http.Request) {
	list := []pairing.Request{}
	if rs := a.o.Server.PairRequests; rs != nil {
		list = rs.List()
	}
	peerapi.WriteJSON(w, http.StatusOK, list)
}

// caHolderName names a PC of this group that holds the CA key, from
// discovery and the registry ("" when none is known).
func (a *API) caHolderName() string {
	mine := a.o.Trust.GroupFingerprint()
	a.mu.Lock()
	var best sighting
	for _, s := range a.seen {
		if s.member && s.b.CA && s.b.Group == mine && s.at.After(best.at) {
			best = s
		}
	}
	a.mu.Unlock()
	if best.b.Fingerprint != "" {
		if p, ok := a.registered(best.b.Fingerprint); ok {
			return p.Name
		}
		return strings.ToLower(best.b.Name)
	}
	for _, p := range a.o.Peers.All() {
		if p.CAHolder {
			return p.Name
		}
	}
	return ""
}

// notCAHolderBody is the 409 of an Allow on a member without the CA key.
type notCAHolderBody struct {
	Error    errorDetail `json:"error"`
	CAHolder string      `json:"ca_holder,omitempty"` // a PC that can allow it, when known
}

func (a *API) handlePairAllow(w http.ResponseWriter, r *http.Request) {
	srv := a.o.Server
	if srv.PairRequests == nil {
		peerapi.WriteError(w, http.StatusServiceUnavailable, peerapi.CodeUnavailable, "join requests are not available on this node")
		return
	}
	req, err := srv.PairRequests.Find(r.PathValue("id"))
	if err != nil {
		writeRequestError(w, r.PathValue("id"), err)
		return
	}
	auditNote(r, "name", req.Name)
	auditNote(r, "fingerprint", req.Fingerprint)
	created := false
	switch {
	case !a.o.Trust.IsMember():
		// The first PC needs no setup: it becomes the group's main PC when it
		// first lets another PC in (as `rc group create <its name>`).
		if err := a.o.Trust.CreateGroup(a.o.Name, false); err != nil && !errors.Is(err, trust.ErrAlreadyInGroup) {
			peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, "could not create the group: "+err.Error())
			return
		} else if err == nil {
			created = true
			auditNote(r, "group_created", a.o.Name)
			a.trustChanged()
		}
	case !a.o.Trust.IsCAHolder():
		a.writeNotCAHolder(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), allowTimeout)
	defer cancel()
	if _, err := srv.DecidePairRequest(ctx, req.ID, pairing.Allowed); err != nil {
		if errors.Is(err, trust.ErrNotCAHolder) {
			a.writeNotCAHolder(w)
			return
		}
		writeRequestError(w, req.Name, err)
		return
	}
	peerapi.WriteJSON(w, http.StatusOK, map[string]any{
		"id": req.ID, "name": req.Name, "fingerprint": req.Fingerprint, "outcome": pairing.Allowed,
		"group": a.self().Group, "group_created": created,
	})
}

func (a *API) writeNotCAHolder(w http.ResponseWriter) {
	holder := a.caHolderName()
	msg := "this PC does not hold the group CA key, so it cannot let PCs in; "
	if holder != "" {
		msg += "approve the request on " + holder
	} else {
		msg += "approve the request on the PC that created the group"
	}
	peerapi.WriteJSON(w, http.StatusConflict, notCAHolderBody{Error: errorDetail{Code: peerapi.CodeNotCAHolder, Message: msg}, CAHolder: holder})
}

func (a *API) handlePairDeny(w http.ResponseWriter, r *http.Request) {
	srv := a.o.Server
	if srv.PairRequests == nil {
		peerapi.WriteError(w, http.StatusServiceUnavailable, peerapi.CodeUnavailable, "join requests are not available on this node")
		return
	}
	req, err := srv.DecidePairRequest(r.Context(), r.PathValue("id"), pairing.Denied)
	if err != nil {
		writeRequestError(w, r.PathValue("id"), err)
		return
	}
	auditNote(r, "name", req.Name)
	auditNote(r, "fingerprint", req.Fingerprint)
	peerapi.WriteJSON(w, http.StatusOK, map[string]any{
		"id": req.ID, "name": req.Name, "fingerprint": req.Fingerprint, "outcome": pairing.Denied,
	})
}

// writeRequestError answers a failed Allow or Deny of the request key.
func writeRequestError(w http.ResponseWriter, key string, err error) {
	var pe *peerapi.Error
	switch {
	case errors.Is(err, pairing.ErrUnknownRequest):
		peerapi.WriteError(w, http.StatusNotFound, peerapi.CodeNotFound, "no join request from "+key+" is waiting (it may have expired or been withdrawn)")
	case errors.Is(err, pairing.ErrAmbiguousRequest):
		peerapi.WriteError(w, http.StatusConflict, CodeAmbiguous, "several waiting join requests come from PCs named "+key+"; use the request id")
	case errors.Is(err, peerapi.ErrJoinerGone):
		peerapi.WriteError(w, http.StatusGone, CodeJoinerGone, key+" stopped waiting before it could be let in; ask it to join again")
	case errors.As(err, &pe):
		peerapi.WriteError(w, pe.Status, pe.Code, pe.Message)
	case errors.Is(err, context.DeadlineExceeded):
		peerapi.WriteError(w, http.StatusGatewayTimeout, CodeUnreachable, key+" did not take its membership in time")
	default:
		peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, err.Error())
	}
}
