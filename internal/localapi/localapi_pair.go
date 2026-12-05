package localapi

import (
	"context"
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

// Easy pairing (spec 7.2), confirmed on both screens: /local/nearby lists
// RigControl PCs on the network that are not in this PC's group;
// /local/pair/join asks one of them to let this PC in and streams what
// happens; the host's owner sees the request in /local/pair/requests and
// answers with .../allow (naming the code shown) or .../deny; the joiner's
// user then finishes with /local/pair/join/{id}/confirm or /decline.

func (a *API) registerPair() {
	a.mux.HandleFunc("GET /local/nearby", a.handleNearby)
	a.mux.Handle("POST /local/pair/join", a.audited(a.handlePairJoin))
	a.mux.Handle("POST /local/pair/join/{id}/confirm", a.audited(a.handleJoinConfirm))
	a.mux.Handle("POST /local/pair/join/{id}/decline", a.audited(a.handleJoinDecline))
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
	// key, when one was seen whose certificate chains to that group's CA
	// (itself when CAHolder and so verified): join requests by name go there.
	Main            string    `json:"main,omitempty"`
	MainFingerprint string    `json:"main_fingerprint,omitempty"`
	LastSeen        time.Time `json:"last_seen"`
}

// inNoGroup reports whether a beacon comes from a PC in no group: it claims
// none and its certificate is self-signed. Older nodes (no Group field) only
// announce while in a group, and their certificates are CA-issued.
func inNoGroup(b discovery.Beacon) bool {
	return b.Group == "" && discovery.SelfSigned(b)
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
	// The CA holder seen most recently for each group, among claimants whose
	// certificate chains to the CA the group fingerprint names.
	main := map[string]sighting{}
	for _, s := range seen {
		if s.b.Group != "" && s.b.CA && discovery.InGroup(s.b) && s.at.After(main[s.b.Group].at) {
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

// joinTarget picks the nearby PC to ask. A fingerprint is an explicit pick
// and is never replaced. A name (or address) names a PC; when that PC does
// not itself claim the CA key and is in a group whose CA holder was seen
// (and proven a member of that group, see Nearby.Main), the CA holder is
// asked instead (only it can let PCs in), and the code event shows the user
// which PC that is.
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
	if fp == "" && !t.CAHolder && t.MainFingerprint != "" && t.MainFingerprint != t.Fingerprint {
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

// pairJoinEvent is one line of /local/pair/join's response stream:
//
//	{"phase":"code","id","code","host","host_fingerprint","expires"}
//	{"phase":"approved"}            then confirm or decline
//	{"outcome":"allowed","group",…} | {"outcome":"denied"|"expired"|"replaced"|"declined"}
//	| {"outcome":"error","error":{"code","message"}}
type pairJoinEvent struct {
	Phase           string    `json:"phase,omitempty"`
	ID              string    `json:"id,omitempty"`
	Code            string    `json:"code,omitempty"`
	Host            string    `json:"host,omitempty"`
	HostFingerprint string    `json:"host_fingerprint,omitempty"`
	Expires         time.Time `json:"expires,omitzero"`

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

var errNowCAHolder = errors.New("this PC now holds the CA key of its own group (it let another PC in while it waited); " +
	"joining another group would discard it, so the join was declined; ask again with force to join anyway")

// joinWait is a join this PC is making, by request id, for confirm/decline.
type joinWait struct {
	approved bool
	answer   chan bool // buffered 1
	cancel   context.CancelFunc
}

func (a *API) putJoin(id string, j *joinWait) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.joins[id] = j
}

func (a *API) dropJoin(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.joins, id)
}

// handlePairJoin asks a nearby PC to let this PC in and streams the events.
// After the host's owner allowed it waits for /local/pair/join/{id}/confirm
// (or /decline); only then is the membership issued and stored, as
// `rc group join` stores it. Ending the request withdraws the join request.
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
	switch {
	case a.o.Trust.IsCAHolder() && !req.Force:
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeExists,
			"this machine holds the CA key of its own group; joining another group discards it (force to proceed)")
		return
	case a.o.Trust.IsMember() && !req.Force:
		peerapi.WriteError(w, http.StatusConflict, CodeAlreadyInGroup,
			"this PC is already in a group; joining another one leaves it (force to proceed)")
		return
	}
	t, ok := a.joinTarget(w, req.Machine, req.Fingerprint)
	if !ok {
		return
	}
	a.mu.Lock()
	a.joining++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.joining--
		a.mu.Unlock()
	}()
	auditNote(r, "host", t.Name)
	auditNote(r, "host_fingerprint", t.Fingerprint)
	// The join ends with the caller, at shutdown, or after the request's ten
	// minutes (plus slack: the host says "expired" first).
	ctx, cancel := context.WithTimeout(r.Context(), pairing.RequestTTL+time.Minute)
	defer cancel()
	stop := context.AfterFunc(a.ctx, cancel)
	defer stop()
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
	jw := &joinWait{answer: make(chan bool, 1), cancel: cancel}
	var id string
	defer func() {
		if id != "" {
			a.dropJoin(id)
		}
	}()
	hooks := peerapi.JoinHooks{
		Code: func(p peerapi.PairPending) {
			id = p.ID
			a.putJoin(id, jw)
			send(pairJoinEvent{Phase: "code", ID: p.ID, Code: p.Code, Host: t.Name, HostFingerprint: t.Fingerprint, Expires: p.Expires})
		},
		Approved: func() {
			a.mu.Lock()
			jw.approved = true
			a.mu.Unlock()
			send(pairJoinEvent{Phase: "approved"})
		},
		// Confirm runs on its own goroutine: it only waits, never writes.
		Confirm: func(hctx context.Context) (bool, error) {
			select {
			case ok := <-jw.answer:
				// This PC may have become the main PC of a group of its own
				// while it waited (it let another PC in): joining would
				// discard that group's CA key.
				if ok && a.o.Trust.IsCAHolder() && !req.Force {
					return false, errNowCAHolder
				}
				return ok, nil
			case <-hctx.Done():
				return false, hctx.Err()
			}
		},
	}
	host, err := peerapi.RequestJoin(ctx, a.o.Trust, t.Addr, t.Fingerprint, a.o.Name, a.listenPort(), hooks)
	if err != nil {
		outcome := "error"
		switch {
		case errors.Is(err, peerapi.ErrJoinDenied):
			outcome = string(pairing.Denied)
		case errors.Is(err, peerapi.ErrJoinExpired):
			outcome = string(pairing.Expired)
		case errors.Is(err, peerapi.ErrJoinReplaced):
			outcome = string(pairing.Replaced)
		case errors.Is(err, errNowCAHolder):
			err = &peerapi.Error{Status: http.StatusConflict, Code: peerapi.CodeNowCAHolder, Message: errNowCAHolder.Error()}
		case errors.Is(err, peerapi.ErrJoinDeclined), jw.declined():
			outcome = "declined"
		case a.ctx.Err() != nil:
			err = &peerapi.Error{Status: http.StatusServiceUnavailable, Code: peerapi.CodeShuttingDown, Message: "the RigControl service is shutting down"}
		case r.Context().Err() != nil:
			auditNote(r, "outcome", "cancelled")
			return // the caller went away
		case errors.Is(err, context.DeadlineExceeded):
			outcome = string(pairing.Expired)
		}
		auditNote(r, "outcome", outcome)
		if outcome != "error" {
			send(pairJoinEvent{Outcome: outcome})
			return
		}
		status, code, msg, holder := joinErrorParts(t.Name, err)
		if !started {
			writeErrorHolder(w, status, code, msg, holder)
			return
		}
		send(pairJoinEvent{Outcome: "error", Error: &errorDetail{Code: code, Message: msg}})
		return
	}
	auditNote(r, "outcome", string(pairing.Allowed))
	a.trustChanged()
	// The host is reachable at the address the request went to.
	host.Addr, host.LastSeen = t.Addr, time.Now().UTC()
	ev := pairJoinEvent{Outcome: string(pairing.Allowed)}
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

// declined reports whether the user declined before the host approved (the
// join was then cancelled rather than declined on the wire).
func (j *joinWait) declined() bool {
	select {
	case ok := <-j.answer:
		j.answer <- ok
		return !ok
	default:
		return false
	}
}

// handleJoinConfirm finishes a join the host's owner allowed.
func (a *API) handleJoinConfirm(w http.ResponseWriter, r *http.Request) {
	a.answerJoin(w, r, true)
}

// handleJoinDecline abandons a join: after the host allowed it tells the
// host so; before, it withdraws the request.
func (a *API) handleJoinDecline(w http.ResponseWriter, r *http.Request) {
	a.answerJoin(w, r, false)
}

func (a *API) answerJoin(w http.ResponseWriter, r *http.Request, ok bool) {
	id := r.PathValue("id")
	a.mu.Lock()
	jw := a.joins[id]
	approved := jw != nil && jw.approved
	a.mu.Unlock()
	switch {
	case jw == nil:
		peerapi.WriteError(w, http.StatusNotFound, peerapi.CodeNotFound, "no join "+id+" is in progress on this PC")
		return
	case ok && !approved:
		peerapi.WriteError(w, http.StatusConflict, CodeNotApproved, "the other PC has not allowed this join yet")
		return
	}
	select {
	case jw.answer <- ok:
	default: // answered already
	}
	if !ok && !approved {
		jw.cancel()
	}
	verb := "confirmed"
	if !ok {
		verb = "declined"
	}
	peerapi.WriteJSON(w, http.StatusOK, map[string]string{"id": id, "answer": verb})
}

// joinErrorParts maps a failed join request like handleJoin does.
func joinErrorParts(host string, err error) (int, string, string, string) {
	var pe *peerapi.Error
	switch {
	case errors.As(err, &pe):
		return pe.Status, pe.Code, pe.Message, pe.CAHolder
	case errors.Is(err, peerapi.ErrWrongMachine):
		return http.StatusBadGateway, CodeWrongMachine,
			"the PC at " + host + "'s address is a different machine than the one discovery announced: " + err.Error(), ""
	case peerapi.IsUnreachable(err):
		return http.StatusBadGateway, CodeUnreachable, host + " is unreachable: " + err.Error(), ""
	}
	return http.StatusForbidden, peerapi.CodeForbidden, err.Error(), ""
}

// errorBodyHolder is an error reply that may name a CA holder.
type errorBodyHolder struct {
	Error    errorDetail `json:"error"`
	CAHolder string      `json:"ca_holder,omitempty"` // a PC that can let PCs in, when known
}

func writeErrorHolder(w http.ResponseWriter, status int, code, msg, holder string) {
	peerapi.WriteJSON(w, status, errorBodyHolder{Error: errorDetail{Code: code, Message: msg}, CAHolder: holder})
}

// handlePairRequests lists the pending join requests. While join requests
// are paused the X-Pair-Paused-Until header (and /local/self's
// pair_paused_until) says until when (RFC 3339).
func (a *API) handlePairRequests(w http.ResponseWriter, r *http.Request) {
	list := []pairing.Request{}
	if rs := a.o.Server.PairRequests; rs != nil {
		list = rs.List()
	}
	if t := a.pairPausedUntil(); !t.IsZero() {
		w.Header().Set("X-Pair-Paused-Until", t.UTC().Format(time.RFC3339))
	}
	peerapi.WriteJSON(w, http.StatusOK, list)
}

func (a *API) pairPausedUntil() time.Time {
	if a.o.Server == nil || a.o.Server.PairRequests == nil {
		return time.Time{}
	}
	return a.o.Server.PairRequests.PausedUntil()
}

// CAHolderName names a PC of this group that holds the CA key, from
// discovery and the registry ("" when none is known); peerapi.Server's
// CAHolderName.
func (a *API) CAHolderName() string {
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

// handlePairAllow allows a pending join request. The body names the code
// shown with it ({"code":"482913"}), so the PC allowed is the one whose code
// the owner compared. A PC in no group creates its group only once the
// joiner confirms.
func (a *API) handlePairAllow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code        string `json:"code"`
		Fingerprint string `json:"fingerprint"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	key := r.PathValue("id")
	a.mu.Lock()
	joining := a.joining
	a.mu.Unlock()
	if joining > 0 {
		peerapi.WriteError(w, http.StatusConflict, CodeJoinInProgress,
			"this PC is itself asking to join another PC; finish or cancel that first")
		return
	}
	pr, err := a.o.Server.PairRequests.Find(key)
	if err != nil {
		writeRequestError(w, key, err)
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "code is required: the code both PCs show")
		return
	}
	if fp := strings.TrimSpace(req.Fingerprint); fp != "" && pr.Fingerprint != fp {
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeWrongCode, "the request "+key+" comes from another PC (another key)")
		return
	}
	d, err := a.o.Server.DecidePairRequest(key, req.Code, pairing.Allowed)
	if d.Request.ID != "" {
		auditNote(r, "name", d.Request.Name)
		auditNote(r, "fingerprint", d.Request.Fingerprint)
	}
	if err != nil {
		if errors.Is(err, trust.ErrNotCAHolder) {
			holder := a.CAHolderName()
			writeErrorHolder(w, http.StatusConflict, peerapi.CodeNotCAHolder, peerapi.NotCAHolderMessage(holder), holder)
			return
		}
		writeRequestError(w, key, err)
		return
	}
	peerapi.WriteJSON(w, http.StatusOK, map[string]any{
		"id": d.Request.ID, "name": d.Request.Name, "fingerprint": d.Request.Fingerprint, "state": d.Request.State,
		"group": a.self().Group,
	})
}

func (a *API) handlePairDeny(w http.ResponseWriter, r *http.Request) {
	d, err := a.o.Server.DecidePairRequest(r.PathValue("id"), "", pairing.Denied)
	if err != nil {
		writeRequestError(w, r.PathValue("id"), err)
		return
	}
	auditNote(r, "name", d.Request.Name)
	auditNote(r, "fingerprint", d.Request.Fingerprint)
	peerapi.WriteJSON(w, http.StatusOK, map[string]any{
		"id": d.Request.ID, "name": d.Request.Name, "fingerprint": d.Request.Fingerprint, "outcome": pairing.Denied,
	})
}

// writeRequestError answers a failed Allow or Deny of the request key.
func writeRequestError(w http.ResponseWriter, key string, err error) {
	switch {
	case errors.Is(err, pairing.ErrUnknownRequest):
		peerapi.WriteError(w, http.StatusNotFound, peerapi.CodeNotFound, "no join request from "+key+" is waiting (it may have expired or been withdrawn)")
	case errors.Is(err, pairing.ErrAmbiguousRequest):
		peerapi.WriteError(w, http.StatusConflict, CodeAmbiguous, "several waiting join requests come from PCs named "+key+"; use the request id")
	case errors.Is(err, peerapi.ErrWrongCode):
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeWrongCode, "that is not the code of the request from "+key+"; check the code the other PC shows")
	case errors.Is(err, pairing.ErrNotWaiting):
		peerapi.WriteError(w, http.StatusConflict, CodeNotWaiting, "the request from "+key+" was already allowed; finish on that PC")
	default:
		peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, err.Error())
	}
}
