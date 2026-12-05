package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/testenv"
)

type nearbyRow struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	Addr        string `json:"addr"`
	Group       string `json:"group"`
	CAHolder    bool   `json:"ca_holder"`
	Main        string `json:"main"`
}

type pendingRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	IP          string `json:"ip"`
	Code        string `json:"code"`
	State       string `json:"state"`
}

type joinEvent struct {
	Phase           string `json:"phase"`
	ID              string `json:"id"`
	Code            string `json:"code"`
	Host            string `json:"host"`
	HostFingerprint string `json:"host_fingerprint"`
	Outcome         string `json:"outcome"`
	Group           *struct {
		Member bool   `json:"member"`
		Name   string `json:"name"`
	} `json:"group"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

// startJoin opens POST /local/pair/join on n and returns its events as they
// arrive (the channel closes when the stream ends), or the error reply.
func startJoin(t *testing.T, n *testenv.Node, body map[string]any) (<-chan joinEvent, context.CancelFunc, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://local/local/pair/join", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.Local().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, cancel, peerapi.ResponseError(resp)
	}
	ch := make(chan joinEvent, 4)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		dec := json.NewDecoder(resp.Body)
		for {
			var ev joinEvent
			if dec.Decode(&ev) != nil {
				return
			}
			ch <- ev
		}
	}()
	return ch, cancel, nil
}

func mustStartJoin(t *testing.T, n *testenv.Node, machine string) (<-chan joinEvent, context.CancelFunc) {
	t.Helper()
	ch, cancel, err := startJoin(t, n, map[string]any{"machine": machine})
	if err != nil {
		t.Fatalf("pair/join %s: %v", machine, err)
	}
	return ch, cancel
}

func nextEvent(t *testing.T, ch <-chan joinEvent) joinEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("join stream ended")
		}
		return ev
	case <-time.After(15 * time.Second):
		t.Fatal("no join event")
	}
	return joinEvent{}
}

func pending(t *testing.T, n *testenv.Node) []pendingRow {
	t.Helper()
	var rows []pendingRow
	if err := n.LocalJSON(http.MethodGet, "/local/pair/requests", nil, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// waitRegistered waits until n has registered the machine with key fp at an
// address (the host learns the joiner's address in the background).
func waitRegistered(t *testing.T, n *testenv.Node, fp string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if p, ok := n.Svc.Peers().ByFingerprint(fp); ok && p.Addr != "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never registered %s with an address", n.Name, fp)
		}
	}
}

func machineNames(t *testing.T, n *testenv.Node) map[string]bool {
	t.Helper()
	var ms []struct {
		Name   string `json:"name"`
		Online bool   `json:"online"`
		Member bool   `json:"member"`
	}
	if err := n.LocalJSON(http.MethodGet, "/local/machines", nil, &ms); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range ms {
		out[m.Name] = m.Online && m.Member
	}
	return out
}

// Two fresh PCs: the laptop finds the desk, asks to join, the desk's owner
// sees the same code and allows; the desk becomes the group's main PC.
func TestEasyPairing_RequestAllow(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	desk.Sees(lap)

	// Neither is in a group: each lists the other as nearby, not as a machine.
	var near []nearbyRow
	if err := lap.LocalJSON(http.MethodGet, "/local/nearby", nil, &near); err != nil {
		t.Fatal(err)
	}
	if len(near) != 1 || near[0].Name != "desk" || near[0].Fingerprint != desk.Svc.Trust().Fingerprint() ||
		near[0].Addr != desk.Addr() || near[0].Group != "" || near[0].CAHolder {
		t.Fatalf("nearby = %+v", near)
	}
	if ms := machineNames(t, lap); len(ms) != 1 {
		t.Fatalf("machines lists a PC in no group: %v", ms)
	}

	events, _ := mustStartJoin(t, lap, "desk")
	first := nextEvent(t, events)
	if first.Phase != "code" || !regexp.MustCompile(`^\d{3} \d{3}$`).MatchString(first.Code) || first.Host != "desk" ||
		first.HostFingerprint != desk.Svc.Trust().Fingerprint() || first.ID == "" {
		t.Fatalf("first event %+v", first)
	}
	rows := pending(t, desk)
	if len(rows) != 1 || rows[0].Name != "laptop" || rows[0].Code != first.Code || rows[0].IP != "127.0.0.1" ||
		rows[0].Fingerprint != lap.Svc.Trust().Fingerprint() {
		t.Fatalf("desk sees %+v, laptop shows %q", rows, first.Code)
	}

	allowPath := "/local/pair/requests/" + rows[0].ID + "/allow"
	// Allow names the code the owner compared.
	err := desk.LocalJSON(http.MethodPost, allowPath, struct{}{}, nil)
	if pe := asPE(err); pe == nil || pe.Status != http.StatusBadRequest {
		t.Fatalf("allow without a code: %v", err)
	}
	if first.Code != "000 000" {
		err = desk.LocalJSON(http.MethodPost, allowPath, map[string]string{"code": "000000"}, nil)
		if pe := asPE(err); pe == nil || pe.Code != "wrong_code" {
			t.Fatalf("allow with another code: %v", err)
		}
	}
	var res struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if err := desk.LocalJSON(http.MethodPost, allowPath, map[string]string{"code": strings.ReplaceAll(first.Code, " ", "")}, &res); err != nil {
		t.Fatal(err)
	}
	if res.Name != "laptop" || res.State != "approved" {
		t.Fatalf("allow = %+v", res)
	}
	if ev := nextEvent(t, events); ev.Phase != "approved" {
		t.Fatalf("after allow: %+v", ev)
	}
	// Nothing is issued, and the desk makes no group, until the laptop
	// confirms.
	if lap.Svc.Trust().IsMember() || desk.Svc.Trust().IsMember() {
		t.Fatal("membership or group made before the laptop confirmed")
	}
	if _, ok := desk.Svc.Peers().ByFingerprint(lap.Svc.Trust().Fingerprint()); ok {
		t.Fatal("desk registered the laptop before it confirmed")
	}
	if rows := pending(t, desk); len(rows) != 1 || rows[0].State != "approved" {
		t.Fatalf("desk requests after allow: %+v", rows)
	}
	if err := lap.LocalJSON(http.MethodPost, "/local/pair/join/"+first.ID+"/confirm", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	last := nextEvent(t, events)
	if last.Outcome != "allowed" || last.Group == nil || !last.Group.Member || last.Group.Name != "desk" {
		t.Fatalf("last event %+v", last)
	}
	if !lap.Svc.Trust().CACert().Equal(desk.Svc.Trust().CACert()) || lap.Svc.Trust().IsCAHolder() ||
		!desk.Svc.Trust().IsCAHolder() || desk.Svc.Trust().CACert().Subject.CommonName != "desk" {
		t.Fatal("laptop is not a plain member of the group the desk created")
	}
	if len(pending(t, desk)) != 0 {
		t.Fatal("request still pending")
	}

	// Both list each other.
	waitRegistered(t, desk, lap.Svc.Trust().Fingerprint())
	if ms := machineNames(t, desk); !ms["laptop"] {
		t.Fatalf("desk machines %v", ms)
	}
	if ms := machineNames(t, lap); !ms["desk"] {
		t.Fatalf("laptop machines %v", ms)
	}
	// The desk is no longer "nearby" for the laptop.
	if err := lap.LocalJSON(http.MethodGet, "/local/nearby", nil, &near); err != nil || len(near) != 0 {
		t.Fatalf("nearby after joining = %+v %v", near, err)
	}

	// The decision is in the desk's audit log.
	evs, err := desk.Peer("desk").Audit(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var allow, request bool
	for _, e := range evs {
		switch e.Action {
		case "POST /local/pair/requests/{id}/allow":
			allow = e.Args["name"] == "laptop" && e.Args["id"] == rows[0].ID && e.Result == "200"
		case "POST /v1/pair/request":
			request = e.Args["outcome"] == "allowed" && e.Peer == "laptop"
		}
	}
	if !allow || !request {
		t.Fatalf("audit: allow %v request %v in %+v", allow, request, evs)
	}
}

func asPE(err error) *peerapi.Error {
	e, _ := err.(*peerapi.Error)
	return e
}

// A member without the CA key refuses join requests up front, naming the
// main PC; asking by name goes to the main PC once it was heard, asking by
// fingerprint never goes anywhere else.
func TestEasyPairing_NotCAHolderAndNoRedirectOfExplicitPick(t *testing.T) {
	ns := testenv.Group(t, "desk", "laptop")
	desk, lap := ns[0], ns[1]
	nas := testenv.StartNode(t, "nas")
	lap.Sees(desk)
	nas.Sees(lap) // nas has not heard the desk: it asks the laptop

	_, _, err := startJoin(t, nas, map[string]any{"machine": "laptop"})
	if pe := asPE(err); pe == nil || pe.Status != http.StatusConflict || pe.Code != "not_ca_holder" ||
		pe.CAHolder != "desk" || !strings.Contains(pe.Message, "desk") {
		t.Fatalf("join via a member: %v", err)
	}
	if len(pending(t, lap)) != 0 {
		t.Fatal("request queued on a member")
	}

	nas.Sees(desk)
	var near []nearbyRow
	if err := nas.LocalJSON(http.MethodGet, "/local/nearby", nil, &near); err != nil {
		t.Fatal(err)
	}
	for _, n := range near {
		if n.Main != "desk" {
			t.Fatalf("nearby row without its main PC: %+v", n)
		}
	}
	// An explicit pick by fingerprint is not redirected.
	_, _, err = startJoin(t, nas, map[string]any{"fingerprint": lap.Svc.Trust().Fingerprint()})
	if pe := asPE(err); pe == nil || pe.Code != "not_ca_holder" {
		t.Fatalf("join by the laptop's fingerprint: %v", err)
	}
	if len(pending(t, desk)) != 0 {
		t.Fatal("an explicit pick was redirected to the desk")
	}
	// By name it goes to the main PC, and the code event says which.
	events, cancel := mustStartJoin(t, nas, "laptop")
	ev := nextEvent(t, events)
	if ev.Host != "desk" || ev.HostFingerprint != desk.Svc.Trust().Fingerprint() {
		t.Fatalf("asked %+v, want the CA holder", ev)
	}
	// Ending the local request withdraws the join request.
	cancel()
	for deadline := time.Now().Add(10 * time.Second); len(pending(t, desk)) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("cancelled request still waiting on the desk")
		}
	}
}

// Declining on the joiner after the host allowed leaves nothing behind.
func TestEasyPairing_DeclineAfterAllow(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	events, _ := mustStartJoin(t, lap, "desk")
	first := nextEvent(t, events)
	if err := lap.LocalJSON(http.MethodPost, "/local/pair/join/"+first.ID+"/confirm", struct{}{}, nil); asPE(err) == nil || asPE(err).Code != "not_approved" {
		t.Fatalf("confirm before allow: %v", err)
	}
	if err := desk.LocalJSON(http.MethodPost, "/local/pair/requests/laptop/allow", map[string]string{"code": first.Code}, nil); err != nil {
		t.Fatal(err)
	}
	if ev := nextEvent(t, events); ev.Phase != "approved" {
		t.Fatalf("after allow: %+v", ev)
	}
	if err := lap.LocalJSON(http.MethodPost, "/local/pair/join/"+first.ID+"/decline", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	if ev := nextEvent(t, events); ev.Outcome != "declined" {
		t.Fatalf("after decline: %+v", ev)
	}
	if lap.Svc.Trust().IsMember() || desk.Svc.Trust().IsMember() || len(desk.Svc.Peers().All()) != 0 || len(pending(t, desk)) != 0 {
		t.Fatal("declined join changed something")
	}
}

// The CLI: `rc group join <name>` on one PC, `rc group requests` and
// `rc group allow <name>` / `rc group deny <name>` on the other.
func TestCLI_GroupJoinByNameAllowDeny(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	nas := testenv.StartNode(t, "nas")
	lap.Sees(desk)
	nas.Sees(desk)

	type rcResult struct {
		out, errs string
		code      int
	}
	join := func(n *testenv.Node) <-chan rcResult {
		ch := make(chan rcResult, 1)
		go func() {
			o, e, c := n.RC("group", "join", "desk", "--yes")
			ch <- rcResult{o, e, c}
		}()
		return ch
	}
	waitPending := func(name string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			out, _, _ := desk.RC("group", "requests", "--json")
			var rows []pendingRow
			mustJSON(t, out, &rows)
			for _, r := range rows {
				if r.Name == name {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never asked", name)
			}
		}
	}
	result := func(ch <-chan rcResult) rcResult {
		t.Helper()
		select {
		case r := <-ch:
			return r
		case <-time.After(15 * time.Second):
			t.Fatal("rc group join did not finish")
		}
		return rcResult{}
	}

	lapDone := join(lap)
	waitPending("laptop")
	out, _, code := desk.RC("group", "requests")
	if code != 0 || !strings.Contains(out, "laptop") || !strings.Contains(out, "127.0.0.1") {
		t.Fatalf("requests table: %d\n%s", code, out)
	}
	listed := regexp.MustCompile(`\d{3} \d{3}`).FindString(out)
	if listed != "000 000" {
		if _, errs, code := desk.RC("group", "allow", "laptop", "--code", "000000"); code != 1 || !strings.Contains(errs, "not the code") {
			t.Fatalf("allow with another code: %d %s", code, errs)
		}
	}
	out, errs, code := desk.RC("group", "allow", "laptop", "--code", strings.ReplaceAll(listed, " ", ""))
	if code != 0 || !strings.Contains(out, "allowed laptop") {
		t.Fatalf("allow: %d %s %s", code, out, errs)
	}
	r := result(lapDone)
	if r.code != 0 || !strings.Contains(r.out, "Asking desk … code "+listed+" — click Allow there") || !strings.Contains(r.out, "joined the group of desk") {
		t.Fatalf("join: %d\n%s\n%s", r.code, r.out, r.errs)
	}
	if out, _, _ := lap.RC("group", "status", "--json"); !strings.Contains(out, `"member": true`) {
		t.Fatalf("laptop status: %s", out)
	}

	nasDone := join(nas)
	waitPending("nas")
	if out, errs, code := desk.RC("group", "deny", "nas"); code != 0 || !strings.Contains(out, "denied nas") {
		t.Fatalf("deny: %d %s %s", code, out, errs)
	}
	r = result(nasDone)
	if r.code != 1 || !strings.Contains(r.errs, "desk denied the request") {
		t.Fatalf("denied join: %d\n%s\n%s", r.code, r.out, r.errs)
	}
	if nas.Svc.Trust().IsMember() {
		t.Fatal("denied PC joined")
	}
	// Nothing left to answer.
	if _, errs, code := desk.RC("group", "allow", "nas", "--code", "123456"); code != 1 || !strings.Contains(errs, "no join request") {
		t.Fatalf("allow with nothing waiting: %d %s", code, errs)
	}
	// The old forms still parse: a code join needs both arguments.
	if _, _, code := lap.RC("group", "join", "a", "b", "c"); code != 2 {
		t.Fatalf("three arguments: exit %d", code)
	}
}

// Stopping the asked PC ends the join with shutting_down.
func TestEasyPairing_HostShutdownEndsJoin(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	events, _ := mustStartJoin(t, lap, "desk")
	nextEvent(t, events)
	desk.Stop()
	ev := nextEvent(t, events)
	if ev.Outcome != "error" || ev.Error == nil || ev.Error.Code != "shutting_down" {
		t.Fatalf("after the desk stopped: %+v", ev)
	}
}

// A PC already in a group asks to join another only with force.
func TestEasyPairing_AlreadyInGroupNeedsForce(t *testing.T) {
	ns := testenv.Group(t, "desk", "laptop")
	lap := ns[1]
	nas := testenv.StartNode(t, "nas")
	lap.Sees(nas)
	_, _, err := startJoin(t, lap, map[string]any{"machine": "nas"})
	if pe := asPE(err); pe == nil || pe.Status != http.StatusConflict || pe.Code != "already_in_group" {
		t.Fatalf("join from a member: %v", err)
	}
	if _, errs, code := lap.RC("group", "join", "nas", "--yes"); code != 1 || !strings.Contains(errs, "--force") {
		t.Fatalf("rc group join from a member: %d %s", code, errs)
	}
	var self struct {
		Group struct {
			Member bool `json:"member"`
		} `json:"group"`
	}
	if err := lap.LocalJSON(http.MethodGet, "/local/self", nil, &self); err != nil || !self.Group.Member {
		t.Fatalf("self: %+v %v", self, err)
	}
	// With force the request goes out.
	events, cancel, err := startJoin(t, lap, map[string]any{"machine": "nas", "force": true})
	if err != nil {
		t.Fatalf("join with force: %v", err)
	}
	defer cancel()
	if ev := nextEvent(t, events); ev.Phase != "code" || ev.Host != "nas" {
		t.Fatalf("join with force: %+v", ev)
	}
}

// A PC that is itself asking to join cannot allow others; one that became a
// CA holder while it waited declines its own join.
func TestEasyPairing_AllowWhileJoiningAndCAHolderRecheck(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	nas := testenv.StartNode(t, "nas")
	lap.Sees(desk)
	desk.Sees(nas)

	// desk asks nas while laptop asks desk: desk cannot allow meanwhile.
	deskJoin, cancelDesk := mustStartJoin(t, desk, "nas")
	nextEvent(t, deskJoin)
	lapJoin, _ := mustStartJoin(t, lap, "desk")
	first := nextEvent(t, lapJoin)
	err := desk.LocalJSON(http.MethodPost, "/local/pair/requests/laptop/allow", map[string]string{"code": first.Code}, nil)
	if pe := asPE(err); pe == nil || pe.Code != "join_in_progress" {
		t.Fatalf("allow while joining: %v", err)
	}
	cancelDesk()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		err = desk.LocalJSON(http.MethodPost, "/local/pair/requests/laptop/allow", map[string]string{"code": first.Code}, nil)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("allow after the desk's own join ended: %v", err)
		}
	}
	if ev := nextEvent(t, lapJoin); ev.Phase != "approved" {
		t.Fatalf("after allow: %+v", ev)
	}
	// Meanwhile the laptop became the main PC of a group of its own.
	if err := lap.LocalJSON(http.MethodPost, "/local/group/create", map[string]any{"name": "lapgroup"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := lap.LocalJSON(http.MethodPost, "/local/pair/join/"+first.ID+"/confirm", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	ev := nextEvent(t, lapJoin)
	if ev.Outcome != "error" || ev.Error == nil || ev.Error.Code != "now_ca_holder" {
		t.Fatalf("confirm as a CA holder: %+v", ev)
	}
	if !lap.Svc.Trust().IsCAHolder() || lap.Svc.Trust().CACert().Subject.CommonName != "lapgroup" || desk.Svc.Trust().IsMember() {
		t.Fatal("the laptop's own group was replaced, or the desk made a group")
	}
}

// With --json, rc group join cannot ask; it needs --yes.
func TestCLI_GroupJoinJSONNeedsYes(t *testing.T) {
	lap := testenv.StartNode(t, "laptop")
	if _, errs, code := lap.RC("group", "join", "desk", "--json"); code != 2 || !strings.Contains(errs, "--yes") {
		t.Fatalf("join --json without --yes: %d %s", code, errs)
	}
}
