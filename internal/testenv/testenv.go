// Package testenv starts real RigControl nodes in-process for tests and runs
// the CLI against them.
package testenv

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/config"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/service"
)

// Node is one running node with its own data dir, peer port and control pipe.
type Node struct {
	Name string
	Cfg  config.Config
	Svc  *service.Service // nil while stopped

	t    *testing.T
	opts []service.Option
	addr string // peer API address, 127.0.0.1:port
	hc   *http.Client
}

// UniquePipe returns a fresh control pipe name.
func UniquePipe() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return `\\.\pipe\rc-test-` + hex.EncodeToString(b)
}

// StartNode starts a node named name on loopback: temp DataDir, Port 0,
// DiscoveryPort 0 (discovery off) and a unique pipe. It is stopped at the end
// of the test.
func StartNode(t *testing.T, name string, opts ...service.Option) *Node {
	t.Helper()
	cfg := config.Default()
	cfg.Name = name
	cfg.DataDir = t.TempDir()
	cfg.Pipe = UniquePipe()
	cfg.Port = 0
	cfg.ListenHost = "127.0.0.1"
	cfg.DiscoveryPort = 0
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	n := &Node{Name: name, Cfg: cfg, t: t, opts: withSafeDefaults(opts)}
	n.Start()
	t.Cleanup(n.Stop)
	return n
}

// withSafeDefaults puts options first that keep a test node away from the real
// machine: no power backend (the route answers 503) and no desktop or live session (503).
// Options the test passes come later and override them.
func withSafeDefaults(opts []service.Option) []service.Option {
	return append([]service.Option{service.WithPower(nil), service.WithDesktop(nil), service.WithLive(nil)}, opts...)
}

// Start (re)starts a stopped node with the same data dir and pipe. After the
// first start the node keeps its peer port, so peers' registries stay valid.
func (n *Node) Start() {
	n.t.Helper()
	if n.Svc != nil {
		return
	}
	svc, err := service.Start(context.Background(), n.Cfg, n.opts...)
	if err != nil {
		n.t.Fatalf("start %s: %v", n.Name, err)
	}
	n.Svc = svc
	if n.addr == "" {
		_, port, _ := net.SplitHostPort(svc.Addr())
		n.addr = net.JoinHostPort("127.0.0.1", port)
		n.Cfg.Port, _ = strconv.Atoi(port)
	}
	n.hc = localapi.Dial(n.Cfg)
}

// Stop stops the node (no-op when stopped).
func (n *Node) Stop() {
	if n.Svc == nil {
		return
	}
	if err := n.Svc.Stop(); err != nil {
		n.t.Errorf("stop %s: %v", n.Name, err)
	}
	n.Svc = nil
	n.hc.CloseIdleConnections()
}

// Addr is the node's peer API address (127.0.0.1:port).
func (n *Node) Addr() string { return n.addr }

// Port is the node's peer API port.
func (n *Node) Port() int { return n.Cfg.Port }

// Local is an HTTP client for the node's control pipe (base http://local).
func (n *Node) Local() *http.Client { return n.hc }

// Peer is a peer API client that goes through this node's control pipe to
// machine (this node itself, or a peer via the /m/ proxy).
func (n *Node) Peer(machine string) *peerapi.Client {
	return &peerapi.Client{Base: "http://local/m/" + machine, HTTP: n.hc}
}

// LocalJSON calls a /local/ route with in as the JSON body and decodes the
// reply into out. Error replies become *peerapi.Error.
func (n *Node) LocalJSON(method, path string, in, out any) error {
	c := &peerapi.Client{Base: "http://local", HTTP: n.hc}
	return c.Do(context.Background(), method, path, in, out)
}

// RC runs the rc CLI against this node and returns its output and exit code.
func (n *Node) RC(args ...string) (stdout, stderr string, code int) {
	var o, e bytes.Buffer
	full := append([]string{"--pipe", n.Cfg.Pipe, "--data-dir", n.Cfg.DataDir}, args...)
	code = cli.Execute(full, &o, &e)
	return o.String(), e.String(), code
}

// Group starts one node per name, creates a group on the first and pairs the
// others with it through the local API (pair-code, then join), then
// introduces every node to every other (as `rc add` would, since discovery
// is off in tests).
func Group(t *testing.T, names ...string) []*Node {
	t.Helper()
	return GroupWith(t, nil, names...)
}

// GroupWith is Group with each node started with opts(name) (when opts is
// non-nil), e.g. to give each node its own fakes.
func GroupWith(t *testing.T, opts func(name string) []service.Option, names ...string) []*Node {
	t.Helper()
	nodes := make([]*Node, len(names))
	for i, name := range names {
		var o []service.Option
		if opts != nil {
			o = opts(name)
		}
		nodes[i] = StartNode(t, name, o...)
	}
	if len(nodes) == 0 {
		return nodes
	}
	host := nodes[0]
	must(t, host.LocalJSON(http.MethodPost, "/local/group/create", map[string]any{"name": "test-group"}, nil))
	for _, n := range nodes[1:] {
		var pc struct {
			Code string `json:"code"`
		}
		must(t, host.LocalJSON(http.MethodPost, "/local/group/pair-code", struct{}{}, &pc))
		must(t, n.LocalJSON(http.MethodPost, "/local/group/join", map[string]any{"addr": host.Addr(), "code": pc.Code}, nil))
		// The host learns the joiner's address in the background; wait for
		// it, so it cannot land later and undo a test's registry changes.
		fp := n.Svc.Trust().Fingerprint()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if p, ok := host.Svc.Peers().ByFingerprint(fp); ok && p.Addr != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("host %s never learned the address of %s", host.Name, n.Name)
			}
		}
	}
	for _, a := range nodes {
		for _, b := range nodes {
			if a == b {
				continue
			}
			must(t, a.LocalJSON(http.MethodPost, "/local/peers/add", map[string]any{"addr": b.Addr()}, nil))
		}
	}
	return nodes
}

// Sees makes n record other's reply to n's discovery query as if it had
// arrived from loopback (discovery is off in tests). Call it again after
// other's group changes.
func (n *Node) Sees(other *Node) {
	n.t.Helper()
	rep, err := other.Svc.Answer(n.Svc.QueryPacket())
	must(n.t, err)
	must(n.t, n.Svc.Observe(rep, net.IPv4(127, 0, 0, 1)))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
