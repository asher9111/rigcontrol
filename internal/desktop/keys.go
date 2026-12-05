package desktop

import (
	"fmt"
	"strconv"
	"strings"
)

// Windows virtual-key codes (defined here so this file stays portable).
const (
	VK_BACK     = 0x08
	VK_TAB      = 0x09
	VK_RETURN   = 0x0D
	VK_SHIFT    = 0x10
	VK_CONTROL  = 0x11
	VK_MENU     = 0x12 // alt
	VK_ESCAPE   = 0x1B
	VK_SPACE    = 0x20
	VK_PRIOR    = 0x21 // page up
	VK_NEXT     = 0x22 // page down
	VK_END      = 0x23
	VK_HOME     = 0x24
	VK_LEFT     = 0x25
	VK_UP       = 0x26
	VK_RIGHT    = 0x27
	VK_DOWN     = 0x28
	VK_SNAPSHOT = 0x2C // print screen
	VK_INSERT   = 0x2D
	VK_DELETE   = 0x2E
	VK_LWIN     = 0x5B
	VK_F1       = 0x70 // F1..F24 = 0x70..0x87
)

var modifierKeys = map[string]uint16{
	"ctrl":  VK_CONTROL,
	"alt":   VK_MENU,
	"shift": VK_SHIFT,
	"win":   VK_LWIN,
}

var namedKeys = map[string]uint16{
	"enter":       VK_RETURN,
	"esc":         VK_ESCAPE,
	"tab":         VK_TAB,
	"space":       VK_SPACE,
	"backspace":   VK_BACK,
	"delete":      VK_DELETE,
	"del":         VK_DELETE,
	"home":        VK_HOME,
	"end":         VK_END,
	"pgup":        VK_PRIOR,
	"pgdn":        VK_NEXT,
	"up":          VK_UP,
	"down":        VK_DOWN,
	"left":        VK_LEFT,
	"right":       VK_RIGHT,
	"insert":      VK_INSERT,
	"printscreen": VK_SNAPSHOT,
}

// ParseKeys parses a chord such as "ctrl+shift+esc" into virtual-key codes in
// press order: modifiers first, then the remaining keys.
func ParseKeys(s string) ([]uint16, error) {
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("desktop: empty key chord")
	}
	var mods, keys []uint16
	for _, tok := range strings.Split(s, "+") {
		t := strings.ToLower(strings.TrimSpace(tok))
		if t == "" {
			return nil, fmt.Errorf("desktop: empty key in %q", s)
		}
		if vk, ok := modifierKeys[t]; ok {
			mods = append(mods, vk)
			continue
		}
		if vk, ok := namedKeys[t]; ok {
			keys = append(keys, vk)
			continue
		}
		if len(t) == 1 && ((t[0] >= 'a' && t[0] <= 'z') || (t[0] >= '0' && t[0] <= '9')) {
			c := t[0]
			if c >= 'a' {
				c -= 'a' - 'A'
			}
			keys = append(keys, uint16(c))
			continue
		}
		if t[0] == 'f' && len(t) > 1 {
			if n, err := strconv.Atoi(t[1:]); err == nil && n >= 1 && n <= 24 && t[1:] == strconv.Itoa(n) {
				keys = append(keys, uint16(VK_F1+n-1))
				continue
			}
		}
		return nil, fmt.Errorf("desktop: unknown key %q", tok)
	}
	return append(mods, keys...), nil
}
