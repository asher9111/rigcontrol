// Package sas sends the Secure Attention Sequence (Ctrl+Alt+Del) to the
// console, which only a service can do (sas.dll!SendSAS).
package sas

import "errors"

// ErrUnavailable: this Windows edition has no sas.dll or no SendSAS.
var ErrUnavailable = errors.New("Ctrl+Alt+Del isn't available on this Windows edition")
