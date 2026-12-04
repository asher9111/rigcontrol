package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// defaultPathExt is Windows' PATHEXT when the user's environment has none.
const defaultPathExt = ".COM;.EXE;.BAT;.CMD"

// mergeEnv returns base with every variable that over also sets replaced by
// over's entry (names compare case-insensitively, as on Windows).
func mergeEnv(base, over []string) []string {
	set := make(map[string]bool, len(over))
	for _, kv := range over {
		k, _ := splitEnv(kv)
		set[strings.ToUpper(k)] = true
	}
	out := make([]string, 0, len(base)+len(over))
	for _, kv := range base {
		if k, _ := splitEnv(kv); !set[strings.ToUpper(k)] {
			out = append(out, kv)
		}
	}
	return append(out, over...)
}

// splitEnv splits "NAME=value". A leading '=' belongs to the name, as in the
// per-drive "=C:=C:\dir" entries.
func splitEnv(kv string) (name, value string) {
	if kv == "" {
		return "", ""
	}
	if i := strings.IndexByte(kv[1:], '=') + 1; i > 0 {
		return kv[:i], kv[i+1:]
	}
	return kv, ""
}

// sortEnv returns env sorted by name, case-insensitively, as CreateProcess
// requires for an environment block. Equal names keep their order.
func sortEnv(env []string) []string {
	out := slices.Clone(env)
	slices.SortStableFunc(out, func(a, b string) int {
		ka, _ := splitEnv(a)
		kb, _ := splitEnv(b)
		return strings.Compare(strings.ToUpper(ka), strings.ToUpper(kb))
	})
	return out
}

// lookupEnv returns the last value of name in env (case-insensitive).
func lookupEnv(env []string, name string) (string, bool) {
	val, found := "", false
	for _, kv := range env {
		if k, v := splitEnv(kv); strings.EqualFold(k, name) {
			val, found = v, true
		}
	}
	return val, found
}

// resolveOnUserPath finds the program name runs, using the PATH and PATHEXT
// of env (the user's environment, not ours). A name with a directory part is
// taken relative to cwd instead of being searched for.
func resolveOnUserPath(name, cwd string, env []string) (string, error) {
	pathExt, ok := lookupEnv(env, "PATHEXT")
	if !ok || pathExt == "" {
		pathExt = defaultPathExt
	}
	exts := splitList(pathExt)
	if strings.ContainsAny(name, `\/:`) {
		if !filepath.IsAbs(name) && cwd != "" {
			name = filepath.Join(cwd, name)
		}
		if p, ok := findExecutable(name, exts); ok {
			return p, nil
		}
	} else {
		path, _ := lookupEnv(env, "PATH")
		for _, dir := range splitList(path) {
			if p, ok := findExecutable(filepath.Join(dir, name), exts); ok {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%q: %w in the user's PATH", name, exec.ErrNotFound)
}

// findExecutable tries path as is when it has an extension, then path plus
// each extension, and returns the first regular file.
func findExecutable(path string, exts []string) (string, bool) {
	if filepath.Ext(path) != "" && isFile(path) {
		return path, true
	}
	for _, ext := range exts {
		if isFile(path + ext) {
			return path + ext, true
		}
	}
	return "", false
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// splitList splits a Windows ';' list, dropping quotes and empty entries.
func splitList(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ";") {
		if e = strings.Trim(e, `"`); e != "" {
			out = append(out, e)
		}
	}
	return out
}
