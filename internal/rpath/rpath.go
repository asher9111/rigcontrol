// Package rpath parses "machine:path" command-line arguments. It is purely
// lexical and independent of the OS it runs on: a Linux node may parse Windows
// paths sent by a Windows CLI.
package rpath

import (
	"errors"
	"regexp"
	"strings"
)

var machineRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// ValidName reports whether s is a legal machine name or alias
// (case-insensitive): 2-63 characters of letters, digits and '-', not
// starting with '-'. It is the single source of truth used by Parse.
func ValidName(s string) bool { return machineRe.MatchString(strings.ToLower(s)) }

// Parse splits arg into a machine name and a path. Machine "" means local.
//
//	C:\x, C:, x:foo, \srv\share\x, .\night, night -> local
//	astrorig:D:\NINA                               -> ("astrorig", `D:\NINA`)
//
// Machine names are at least 2 characters, so a single-letter prefix is always
// a drive letter. Machine names are returned lower-case.
func Parse(arg string) (machine, path string, err error) {
	if arg == "" {
		return "", "", errors.New("empty path")
	}
	// UNC paths are local (and may contain ':' later on).
	if strings.HasPrefix(arg, `\`) || strings.HasPrefix(arg, "//") {
		return "", arg, nil
	}
	i := strings.IndexByte(arg, ':')
	if i < 0 {
		return "", arg, nil
	}
	if !ValidName(arg[:i]) {
		return "", arg, nil
	}
	name := strings.ToLower(arg[:i])
	rest := arg[i+1:]
	if rest == "" {
		return "", "", errors.New("missing path after machine name " + name + ":")
	}
	return name, rest, nil
}
