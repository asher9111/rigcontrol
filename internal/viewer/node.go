package viewer

import (
	"context"
	"net/http"
	"net/url"

	"rigcontrol/internal/config"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
)

// Node talks to this PC's RigControl node over its control pipe, like the CLI.
type Node struct{ hc *http.Client }

// NewNode dials the pipe named in cfg (the owner of the pipe is verified).
func NewNode(cfg config.Config) *Node { return &Node{hc: localapi.Dial(cfg)} }

// Client returns a peer API client for machine ("" = this node's /local routes).
func (n *Node) Client(machine string) *peerapi.Client {
	base := "http://local"
	if machine != "" {
		base += "/m/" + url.PathEscape(machine)
	}
	return &peerapi.Client{Base: base, HTTP: n.hc}
}

// Resolve resolves a machine name or alias to its canonical name and fingerprint.
func (n *Node) Resolve(ctx context.Context, machine string) (localapi.Resolved, error) {
	var r localapi.Resolved
	err := n.Client("").Do(ctx, http.MethodGet, "/local/resolve?machine="+url.QueryEscape(machine), nil, &r)
	return r, err
}

// Close drops idle pipe connections.
func (n *Node) Close() { n.hc.CloseIdleConnections() }

// LoadConfig resolves the node configuration exactly like the CLI.
func LoadConfig(dataDir, pipe string) (cfg config.Config, unreadable bool, err error) {
	return config.Resolve(dataDir, pipe)
}
