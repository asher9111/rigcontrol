// Package firewall makes sure the Windows Firewall lets other PCs on the
// local subnet reach this node. It is a no-op on other platforms.
package firewall

import (
	"fmt"
	"io"
	"strings"
)

// run executes a command and returns its combined output and exit code. A
// non-nil err means the command could not be started at all. Tests replace it
// so they never touch the real firewall.
var run func(name string, args ...string) (output []byte, exitCode int, err error)

// elevated reports whether the process is running as administrator. Tests
// replace it; nil means "assume elevated".
var elevated func() bool

const adminHint = "firewall: rule for %s %d is missing and this console isn't running as administrator — run `rc service run` once in an admin console, or other PCs won't be able to connect\n"

// supported is false on platforms without a Windows Firewall.
var supported bool

type rule struct {
	name, protocol string
	port           int
}

// Ensure adds the inbound allow rules for the peer API (TCP port) and
// discovery (UDP discoveryPort, skipped when 0) that are missing, for every
// network type (Windows' Public/Private label does not matter: pairing and
// certificates are what keep strangers out) but only from the local subnet.
// Rules that exist are set to that scope again when elevated (rules from
// before 0.3.4 were Private-only); a non-elevated console leaves them as they
// are. It never fails startup: problems are reported on errw, and added rules
// on out.
func Ensure(port, discoveryPort int, out, errw io.Writer) {
	if !supported || run == nil || port == 0 {
		return
	}
	for _, r := range rules(port, discoveryPort) {
		exists, err := ruleExists(r.name)
		if err != nil {
			fmt.Fprintf(errw, "firewall: cannot check rule %s: %v\n", r.name, err)
			return
		}
		if exists {
			if elevated == nil || elevated() {
				widen(r, errw)
			}
			continue
		}
		if elevated != nil && !elevated() {
			fmt.Fprintf(errw, adminHint, r.protocol, r.port)
			continue
		}
		addOut, code, err := run("netsh", "advfirewall", "firewall", "add", "rule",
			"name="+r.name, "dir=in", "action=allow", "protocol="+r.protocol,
			fmt.Sprintf("localport=%d", r.port), "profile="+profiles, "remoteip=localsubnet")
		switch {
		case err != nil:
			fmt.Fprintf(errw, "firewall: cannot add rule %s: %v\n", r.name, err)
		case code != 0 && denied(addOut):
			fmt.Fprintf(errw, "firewall: rule for %s %d is missing and this console isn't running as administrator — run `rc service run` once in an admin console, or other PCs won't be able to connect\n", r.protocol, r.port)
		case code != 0:
			fmt.Fprintf(errw, "firewall: cannot add rule %s: netsh exited %d: %s\n", r.name, code, strings.TrimSpace(string(addOut)))
		default:
			fmt.Fprintf(out, "firewall: added rule %s (all networks, local subnet only)\n", r.name)
		}
	}
}

// profiles is the rules' network types: all of them.
const profiles = "any"

// widen sets an existing rule's scope to every network type, local subnet
// only (idempotent; quiet unless it fails).
func widen(r rule, errw io.Writer) {
	out, code, err := run("netsh", "advfirewall", "firewall", "set", "rule", "name="+r.name,
		"new", "profile="+profiles, "remoteip=localsubnet")
	switch {
	case err != nil:
		fmt.Fprintf(errw, "firewall: cannot update rule %s: %v\n", r.name, err)
	case code != 0:
		fmt.Fprintf(errw, "firewall: cannot update rule %s: netsh exited %d: %s\n", r.name, code, strings.TrimSpace(string(out)))
	}
}

// rules returns RigControl's rules for the peer API (TCP port) and discovery
// (UDP discoveryPort, none when 0).
func rules(port, discoveryPort int) []rule {
	rs := []rule{{fmt.Sprintf("RigControl TCP %d", port), "TCP", port}}
	if discoveryPort != 0 {
		rs = append(rs, rule{fmt.Sprintf("RigControl UDP %d", discoveryPort), "UDP", discoveryPort})
	}
	return rs
}

// ruleExists reports whether a rule with exactly this name exists.
func ruleExists(name string) (bool, error) {
	_, code, err := run("netsh", "advfirewall", "firewall", "show", "rule", "name="+name)
	return err == nil && code == 0, err
}

// Present reports whether all of RigControl's rules for these ports exist.
// Checking needs no administrator rights. It is false where there is no
// Windows Firewall.
func Present(port, discoveryPort int) bool {
	if !supported || run == nil || port == 0 {
		return false
	}
	for _, r := range rules(port, discoveryPort) {
		if ok, _ := ruleExists(r.name); !ok {
			return false
		}
	}
	return true
}

// Remove deletes RigControl's rules for these ports by their exact names
// ("RigControl TCP <port>", "RigControl UDP <discoveryPort>"). No other rule
// is touched, and a rule that is already gone is not an error.
func Remove(port, discoveryPort int) error {
	if !supported || run == nil || port == 0 {
		return nil
	}
	for _, r := range rules(port, discoveryPort) {
		exists, err := ruleExists(r.name)
		if err != nil {
			return fmt.Errorf("firewall: cannot check rule %s: %w", r.name, err)
		}
		if !exists {
			continue
		}
		out, code, err := run("netsh", "advfirewall", "firewall", "delete", "rule", "name="+r.name)
		if err != nil {
			return fmt.Errorf("firewall: cannot delete rule %s: %w", r.name, err)
		}
		if code != 0 {
			return fmt.Errorf("firewall: cannot delete rule %s: netsh exited %d: %s", r.name, code, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func denied(output []byte) bool {
	s := strings.ToLower(string(output))
	return strings.Contains(s, "elevation") || strings.Contains(s, "administrator") || strings.Contains(s, "access is denied")
}
