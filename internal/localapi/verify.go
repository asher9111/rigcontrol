package localapi

import "errors"

// ErrUntrustedServer is returned by Dial's connections when the control
// pipe is owned by something that is not the node (not SYSTEM, an
// administrator or the calling user).
var ErrUntrustedServer = errors.New("something else is using RigControl's pipe name — refusing to talk to it")
