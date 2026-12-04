package cli

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
)

const nodeDownMsg = "the RigControl node isn't running on this PC — start it with `rc service run`"

// apiError is a failure with a stable machine-readable code, shown as
// {"error":{"code","message"}} under --json.
type apiError struct {
	Code string
	Msg  string
}

func (e *apiError) Error() string { return e.Msg }

// fail builds a coded error with an exit code.
func fail(exit int, code, msg string) error {
	return WithCode(exit, &apiError{Code: code, Msg: msg})
}

// usageFail is a usage error (exit 2) with a message.
func usageFail(msg string) error { return fail(ExitUsage, "usage", msg) }

// node talks to this PC's node over its control pipe.
type node struct {
	hc   *http.Client
	self string // this node's machine name (lazy)
}

func dialNode(opts *Options) (*node, error) {
	cfg, err := loadConfig(opts)
	if err != nil {
		return nil, err
	}
	return &node{hc: localapi.Dial(cfg)}, nil
}

func (n *node) close() { n.hc.CloseIdleConnections() }

func (n *node) client(machine string) *peerapi.Client {
	base := "http://local"
	if machine != "" {
		base += "/m/" + url.PathEscape(machine)
	}
	return &peerapi.Client{Base: base, HTTP: n.hc}
}

// local calls a /local route.
func (n *node) local(ctx context.Context, method, path string, in, out any) error {
	return n.client("").Do(ctx, method, path, in, out)
}

// selfName returns this node's machine name.
func (n *node) selfName(ctx context.Context) (string, error) {
	if n.self == "" {
		var s struct {
			Name string `json:"name"`
		}
		if err := n.local(ctx, http.MethodGet, "/local/self", nil, &s); err != nil {
			return "", mapErr(err, "")
		}
		n.self = s.Name
	}
	return n.self, nil
}

// mapErr turns an error from the local API into a CLI error with the right
// exit code. target names the machine (or address) the call was about.
func mapErr(err error, target string) error {
	if err == nil {
		return nil
	}
	var ce *CodedError
	if errors.As(err, &ce) {
		return err
	}
	var pe *peerapi.Error
	if !errors.As(err, &pe) {
		var ue *url.Error
		if errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) {
			return fail(ExitError, "node_down", nodeDownMsg)
		}
		return fail(ExitError, "error", err.Error())
	}
	msg := pe.Message
	switch pe.Code {
	case localapi.CodeUnknownMachine:
		name := target
		if name == "" {
			name = strings.TrimPrefix(msg, "unknown machine: ")
		}
		return fail(ExitError, pe.Code, "unknown machine "+name+" — run `rc machines` to see the machines in your group")
	case localapi.CodeUnreachable, localapi.CodeWrongMachine:
		if target != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(target)) {
			msg = target + " is unreachable: " + msg
		}
		return fail(ExitUnreachable, pe.Code, msg)
	}
	return fail(ExitError, pe.Code, msg)
}
