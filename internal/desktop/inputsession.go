package desktop

import (
	"context"
	"time"
)

type heldKey struct {
	scan uint16
	ext  bool
}

// InputSession forwards live input events to a Desktop while tracking which
// keys and mouse buttons are currently held, so ReleaseAll can let go of
// everything when the session ends (a stuck Shift or button on the rig would
// be bad). It is NOT safe for concurrent use: drive it from one goroutine.
type InputSession struct {
	d       Desktop
	keys    []heldKey // press order
	buttons []string  // press order, normalised ("left", "right", "middle")
	x, y    int       // last known pointer position
}

// NewInputSession returns a session that sends events to d.
func NewInputSession(d Desktop) *InputSession { return &InputSession{d: d} }

func normButton(b string) string {
	if b == "" {
		return "left"
	}
	return b
}

// Apply sends ev to the desktop and, if it succeeded, updates the held set.
func (s *InputSession) Apply(ctx context.Context, ev InputEvent) error {
	if err := s.d.Input(ctx, ev); err != nil {
		return err
	}
	switch ev.Kind {
	case "move", "click", "scroll", "mousedown", "mouseup":
		s.x, s.y = ev.X, ev.Y
	}
	switch ev.Kind {
	case "keydown":
		k := heldKey{ev.Scan, ev.Ext}
		for _, h := range s.keys {
			if h == k {
				return nil
			}
		}
		s.keys = append(s.keys, k)
	case "keyup":
		k := heldKey{ev.Scan, ev.Ext}
		for i, h := range s.keys {
			if h == k {
				s.keys = append(s.keys[:i], s.keys[i+1:]...)
				break
			}
		}
	case "mousedown":
		b := normButton(ev.Button)
		for _, h := range s.buttons {
			if h == b {
				return nil
			}
		}
		s.buttons = append(s.buttons, b)
	case "mouseup":
		b := normButton(ev.Button)
		for i, h := range s.buttons {
			if h == b {
				s.buttons = append(s.buttons[:i], s.buttons[i+1:]...)
				break
			}
		}
	}
	return nil
}

// ReleaseAll releases every held key (reverse press order) and then every
// held mouse button at the last known pointer position. It attempts every
// release even if some fail and returns the first error. The held set is
// empty afterwards regardless.
//
// It is meant for session teardown, so it detaches from ctx's cancellation
// (keeping its values) and bounds the releases with its own 5 s timeout.
func (s *InputSession) ReleaseAll(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var first error
	note := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	keys, buttons := s.keys, s.buttons
	s.keys, s.buttons = nil, nil
	for i := len(keys) - 1; i >= 0; i-- {
		note(s.d.Input(ctx, InputEvent{Kind: "keyup", Scan: keys[i].scan, Ext: keys[i].ext}))
	}
	for i := len(buttons) - 1; i >= 0; i-- {
		note(s.d.Input(ctx, InputEvent{Kind: "mouseup", Button: buttons[i], X: s.x, Y: s.y}))
	}
	return first
}
