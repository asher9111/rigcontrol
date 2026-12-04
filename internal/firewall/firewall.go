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
// discovery (UDP discoveryPort, skipped when 0) that are missing. Existing
// rules are never modified. It never fails startup: problems are reported on
// errw, and added rules on out.
func Ensure(port, discoveryPort int, out, errw io.Writer) {
	if !supported || run == nil || port == 0 {
		return
	}
	rules := []rule{{fmt.Sprintf("RigControl TCP %d", port), "TCP", port}}
	if discoveryPort != 0 {
		rules = append(rules, rule{fmt.Sprintf("RigControl UDP %d", discoveryPort), "UDP", discoveryPort})
	}
	for _, r := range rules {
		_, code, err := run("netsh", "advfirewall", "firewall", "show", "rule", "name="+r.name)
		if err != nil {
			fmt.Fprintf(errw, "firewall: cannot check rule %s: %v\n", r.name, err)
			return
		}
		if code == 0 {
			continue
		}
		if elevated != nil && !elevated() {
			fmt.Fprintf(errw, adminHint, r.protocol, r.port)
			continue
		}
		addOut, code, err := run("netsh", "advfirewall", "firewall", "add", "rule",
			"name="+r.name, "dir=in", "action=allow", "protocol="+r.protocol,
			fmt.Sprintf("localport=%d", r.port), "profile=private", "remoteip=localsubnet")
		switch {
		case err != nil:
			fmt.Fprintf(errw, "firewall: cannot add rule %s: %v\n", r.name, err)
		case code != 0 && denied(addOut):
			fmt.Fprintf(errw, "firewall: rule for %s %d is missing and this console isn't running as administrator — run `rc service run` once in an admin console, or other PCs won't be able to connect\n", r.protocol, r.port)
		case code != 0:
			fmt.Fprintf(errw, "firewall: cannot add rule %s: netsh exited %d: %s\n", r.name, code, strings.TrimSpace(string(addOut)))
		default:
			fmt.Fprintf(out, "firewall: added rule %s (Private, local subnet)\n", r.name)
		}
	}
}

func denied(output []byte) bool {
	s := strings.ToLower(string(output))
	return strings.Contains(s, "elevation") || strings.Contains(s, "administrator") || strings.Contains(s, "access is denied")
}
