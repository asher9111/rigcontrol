//go:build windows

package main

import (
	"net/url"
	"strings"
)

func urlEscape(s string) string { return url.QueryEscape(s) }

// replacePath puts path (which may carry its own query) before the token in
// the start URL.
func replacePath(start, path string) string {
	u, err := url.Parse(start)
	if err != nil {
		return start
	}
	tok := u.Query().Get("t")
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return u.Scheme + "://" + u.Host + path + sep + "t=" + url.QueryEscape(tok)
}
