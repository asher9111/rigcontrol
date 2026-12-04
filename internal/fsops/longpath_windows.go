package fsops

import (
	"path/filepath"
	"strings"
)

const caseInsensitive = true

// LongPath returns p with the \\?\ prefix so Windows APIs accept paths beyond
// MAX_PATH. Relative paths are returned unchanged.
func LongPath(p string) string {
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || !filepath.IsAbs(p) {
		return p
	}
	p = filepath.Clean(p) // the prefix disables Win32 normalisation
	if strings.HasPrefix(p, `\\`) {
		return `\\?\UNC\` + p[2:]
	}
	return `\\?\` + p
}
