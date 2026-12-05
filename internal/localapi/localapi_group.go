package localapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/trust"
)

// Pairing window limits (global constraints).
const (
	pairTTL      = 10 * time.Minute
	pairAttempts = 3
	defaultGroup = "household"
)

func (a *API) registerGroup() {
	a.mux.Handle("POST /local/group/create", a.audited(a.handleGroupCreate))
	a.mux.Handle("POST /local/group/pair-code", a.audited(a.handlePairCode))
	a.mux.Handle("POST /local/group/join", a.audited(a.handleJoin))
	a.mux.Handle("POST /local/group/promote", a.audited(a.handlePromote))
	a.mux.Handle("POST /local/group/revoke", a.audited(a.handleRevoke))
	a.mux.Handle("POST /local/group/rekey", a.audited(a.handleRekey))
}

// GroupChanged is trustChanged for changes made outside the local API (a
// join confirmed on a PC in no group created its group).
func (a *API) GroupChanged() { a.trustChanged() }

// trustChanged runs after the group CA changed: an open pairing window is
// closed (its code belongs to the old group), connections made under the old
// group are dropped and the node is told (e.g. to restart discovery).
func (a *API) trustChanged() {
	if a.o.Server != nil && a.o.Server.Pairing != nil {
		a.o.Server.Pairing.Close()
	}
	a.o.Pool.Reset()
	if a.o.OnTrustChange != nil {
		a.o.OnTrustChange()
	}
}

// CodeCAHolder refuses revoking a promoted machine without rekey_ack.
const CodeCAHolder = "ca_holder"

func caHolderRevokeMsg(name string) string {
	return name + " was given the group CA key (promote) and can still sign certificates with its copy; " +
		"the revocation is final only after `rc group rekey` on a CA holder and re-pairing every other machine"
}

func notHolder(w http.ResponseWriter) {
	peerapi.WriteError(w, http.StatusForbidden, peerapi.CodeForbidden,
		"this machine does not hold the group CA key (run this on the machine that created the group, or promote one)")
}

func (a *API) handleGroupCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = defaultGroup
	}
	if len(name) > 64 {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "group name is longer than 64 characters")
		return
	}
	if err := a.o.Trust.CreateGroup(name, req.Force); err != nil {
		if errors.Is(err, trust.ErrAlreadyInGroup) {
			peerapi.WriteError(w, http.StatusConflict, peerapi.CodeExists, "this machine is already in a group (force replaces it; every other member must re-join)")
			return
		}
		peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, err.Error())
		return
	}
	a.trustChanged()
	peerapi.WriteJSON(w, http.StatusOK, a.self())
}

func (a *API) handlePairCode(w http.ResponseWriter, r *http.Request) {
	if !a.o.Trust.IsCAHolder() {
		notHolder(w)
		return
	}
	win := a.o.Server.Pairing
	if win == nil {
		peerapi.WriteError(w, http.StatusServiceUnavailable, peerapi.CodeUnavailable, "pairing is not available on this node")
		return
	}
	expires := time.Now().Add(pairTTL).UTC()
	code := win.Open(pairTTL, pairAttempts)
	peerapi.WriteJSON(w, http.StatusOK, map[string]any{"code": code, "expires": expires})
}

func (a *API) handleJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Addr  string `json:"addr"`
		Code  string `json:"code"`
		Force bool   `json:"force"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Addr) == "" || strings.TrimSpace(req.Code) == "" {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "addr and code are required")
		return
	}
	if a.o.Trust.IsCAHolder() && !req.Force {
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeExists,
			"this machine holds the CA key of its own group; joining another group discards it (force to proceed)")
		return
	}
	addr := a.withPort(req.Addr)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	host, err := peerapi.JoinAt(ctx, a.o.Trust, addr, a.o.Name, req.Code, a.listenPort())
	if err != nil {
		var pe *peerapi.Error
		switch {
		case errors.As(err, &pe):
			peerapi.WriteError(w, pe.Status, pe.Code, pe.Message)
		case peerapi.IsUnreachable(err):
			peerapi.WriteError(w, http.StatusBadGateway, CodeUnreachable, err.Error())
		default:
			peerapi.WriteError(w, http.StatusForbidden, peerapi.CodeForbidden, err.Error())
		}
		return
	}
	a.trustChanged()
	// The host is reachable at the address we joined through.
	host.Addr, host.LastSeen = addr, time.Now().UTC()
	resp := map[string]any{"group": a.self().Group}
	if err := a.o.Peers.Upsert(host); err != nil {
		resp["warning"] = "joined, but the host could not be registered: " + err.Error() +
			" (if " + host.Name + " was reinstalled, run `rc forget " + host.Name + " --yes`, then `rc add " + addr + "`)"
	}
	if p, ok := a.registered(host.Fingerprint); ok {
		resp["host"] = Machine{Name: p.Name, Alias: p.Alias, Fingerprint: p.Fingerprint, Addr: p.Addr, Online: true, Member: true, LastSeen: &host.LastSeen}
	}
	peerapi.WriteJSON(w, http.StatusOK, resp)
}

// listenPort is this node's peer API port (0 when unknown).
func (a *API) listenPort() int {
	_, p, err := net.SplitHostPort(a.o.Addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

// Joiner address verification (OnPaired): the joiner installs its membership
// only after the host's reply, so the first tries may fail.
var (
	pairedProbeFor   = 15 * time.Second
	pairedProbeEvery = 300 * time.Millisecond
)

// OnPaired is peerapi.Server.OnPaired: in the background it calls Info at
// addr pinned to the joiner's fingerprint, retrying for a few seconds, and
// records addr in the registry only once the joiner proves its key there.
func (a *API) OnPaired(name, fp, addr string) {
	a.goBG(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, pairedProbeFor)
		defer cancel()
		c := peerapi.NewPinnedClient(a.o.Trust, addr, fp)
		defer c.Close()
		for {
			pctx, pcancel := context.WithTimeout(ctx, probeTimeout)
			info, err := c.Info(pctx)
			pcancel()
			if err == nil {
				a.learned(name, fp, addr, info)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pairedProbeEvery):
			}
		}
	})
}

// resolvePeer finds a registered machine for a group route, answering 404
// when it is unknown.
func (a *API) resolvePeer(w http.ResponseWriter, machine string) (peers.Peer, bool) {
	p, err := a.o.Peers.Resolve(machine)
	if err != nil {
		peerapi.WriteError(w, http.StatusNotFound, CodeUnknownMachine, "unknown machine: "+machine)
		return peers.Peer{}, false
	}
	return p, true
}

func (a *API) handlePromote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Machine string `json:"machine"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !a.o.Trust.IsCAHolder() {
		notHolder(w)
		return
	}
	p, ok := a.resolvePeer(w, req.Machine)
	if !ok {
		return
	}
	if p.Addr == "" || p.Fingerprint == "" {
		peerapi.WriteError(w, http.StatusBadGateway, CodeUnreachable, "no known address for "+p.Name)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := peerapi.Promote(ctx, a.o.Trust, p); err != nil {
		writePeerError(w, p.Name, err)
		return
	}
	resp := map[string]any{"machine": p.Name, "ca_holder": true}
	// Remembered so revoking it later warns that the key copy stays valid.
	if err := a.o.Peers.Upsert(peers.Peer{Name: p.Name, Fingerprint: p.Fingerprint, CAHolder: true}); err != nil {
		resp["warning"] = "promoted, but this could not be recorded: " + err.Error()
	}
	peerapi.WriteJSON(w, http.StatusOK, resp)
}

func (a *API) handleRevoke(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Machine  string `json:"machine"`
		RekeyAck bool   `json:"rekey_ack"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !a.o.Trust.IsCAHolder() {
		notHolder(w)
		return
	}
	p, ok := a.resolvePeer(w, req.Machine)
	if !ok {
		return
	}
	if p.CAHolder && !req.RekeyAck {
		peerapi.WriteError(w, http.StatusConflict, CodeCAHolder, caHolderRevokeMsg(p.Name)+
			"; confirm with rekey_ack (rc group revoke --rekey-ack) to revoke it now anyway")
		return
	}
	if p.Fingerprint == "" {
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeBadRequest, "no fingerprint is known for "+p.Name)
		return
	}
	rl, err := a.o.Trust.Revoke(p.Fingerprint)
	if err != nil {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, err.Error())
		return
	}
	// Spread it now; machines that are offline pick it up on next contact.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	peerapi.Gossip(ctx, a.o.Trust, a.o.Peers.All())
	resp := map[string]any{
		"machine": p.Name, "fingerprint": p.Fingerprint, "revocation_version": rl.Version,
	}
	if p.CAHolder {
		resp["rekey_needed"] = true
		resp["warning"] = caHolderRevokeMsg(p.Name)
	}
	peerapi.WriteJSON(w, http.StatusOK, resp)
}

func (a *API) handleRekey(w http.ResponseWriter, r *http.Request) {
	if !a.o.Trust.IsCAHolder() {
		notHolder(w)
		return
	}
	if err := a.o.Trust.Rekey(); err != nil {
		peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, err.Error())
		return
	}
	a.trustChanged()
	peerapi.WriteJSON(w, http.StatusOK, a.self())
}
