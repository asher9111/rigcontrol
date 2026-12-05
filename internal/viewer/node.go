package viewer

import (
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

// Close drops idle pipe connections.
func (n *Node) Close() { n.hc.CloseIdleConnections() }

// LoadConfig resolves the node configuration like the CLI: dataDir, else
// RC_DATA_DIR, else the built-in default; pipe overrides the config's pipe.
func LoadConfig(dataDir, pipe string) (config.Config, error) {
	if dataDir == "" {
		dataDir = config.Default().DataDir
	}
	cfg, err := config.Load(dataDir)
	if err != nil {
		return cfg, err
	}
	if pipe != "" {
		cfg.Pipe = pipe
	}
	return cfg, nil
}
