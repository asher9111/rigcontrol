// Package winutil holds small Windows helpers shared by the desktop and
// screen packages.
package winutil

import "errors"

// ErrNoDesktop means no input desktop could be opened or attached to.
var ErrNoDesktop = errors.New("winutil: no input desktop available")
