package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"rigcontrol/internal/localapi"
	"rigcontrol/internal/peerapi"
)

const accessDeniedMsg = "this Windows account isn't allowed to use RigControl on this PC — use the account that installed it or an elevated (admin) console"

const nodeDownMsg = "RigControl isn't running on this PC — check `rc service status`; if it isn't installed, run `rc service install` in an admin console (or `rc service run` to try it without installing)"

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
	hc := localapi.Dial(cfg)
	if tr, ok := hc.Transport.(*http.Transport); ok && tr.DialContext != nil {
		dial := tr.DialContext
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			if err != nil && ctx.Err() == nil && !errors.Is(err, localapi.ErrUntrustedServer) {
				return nil, &pipeDialError{err}
			}
			return c, err
		}
	}
	return &node{hc: hc}, nil
}

// pipeDialError marks a failure to connect to the local node's control pipe
// (as opposed to a request that reached the node and then failed or timed out).
type pipeDialError struct{ err error }

func (e *pipeDialError) Error() string { return "control pipe: " + e.err.Error() }
func (e *pipeDialError) Unwrap() error { return e.err }

// warn prints a non-fatal problem on stderr: plain text, or under --json one
// {"warning":{"code","message"}} line.
func warn(cmd *cobra.Command, opts *Options, code, msg string) {
	if opts.JSON {
		_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(map[string]errorBody{"warning": {Code: code, Message: msg}})
		return
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+msg)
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

// resolveMachine resolves a machine name or alias through this PC's node.
func (n *node) resolveMachine(ctx context.Context, machine string) (localapi.Resolved, error) {
	var r localapi.Resolved
	err := n.local(ctx, http.MethodGet, "/local/resolve?machine="+url.QueryEscape(machine), nil, &r)
	return r, mapErr(err, machine)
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
	if errors.Is(err, localapi.ErrUntrustedServer) {
		return fail(ExitError, "untrusted_pipe", localapi.ErrUntrustedServer.Error())
	}
	var pe *peerapi.Error
	if !errors.As(err, &pe) {
		var pd *pipeDialError
		if errors.As(err, &pd) {
			if errors.Is(err, os.ErrPermission) { // ERROR_ACCESS_DENIED on Windows
				return fail(ExitError, "access_denied", accessDeniedMsg)
			}
			return fail(ExitError, "node_down", nodeDownMsg)
		}
		// The request reached the node (or was cut short): a deadline or
		// transport failure on a call about a machine means it did not answer.
		var ue *url.Error
		if target != "" && (errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded)) {
			return fail(ExitUnreachable, localapi.CodeUnreachable, target+" is unreachable: no answer in time")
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
