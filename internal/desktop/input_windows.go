//go:build windows

package desktop

import (
	"fmt"
	"unicode/utf16"
	"unsafe"
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove        = 0x0001
	mouseLeftDown    = 0x0002
	mouseLeftUp      = 0x0004
	mouseRightDown   = 0x0008
	mouseRightUp     = 0x0010
	mouseMiddleDown  = 0x0020
	mouseMiddleUp    = 0x0040
	mouseWheel       = 0x0800
	mouseVirtualDesk = 0x4000
	mouseAbsolute    = 0x8000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
	keyScancode = 0x0008

	wheelDelta = 120
)

// input mirrors the Win32 INPUT struct. On amd64 it is a uint32 type, 4 bytes
// of padding (the union is 8-aligned) and a 32-byte union: 40 bytes total.
type input struct {
	typ uint32
	_   uint32
	u   [4]uint64
}

type mouseInput struct {
	dx, dy int32
	data   uint32
	flags  uint32
	time   uint32
	extra  uintptr
}

type keybdInput struct {
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	extra uintptr
}

func (i *input) mouse() mouseInput { return *(*mouseInput)(unsafe.Pointer(&i.u)) }
func (i *input) key() keybdInput   { return *(*keybdInput)(unsafe.Pointer(&i.u)) }

func mouseEvent(dx, dy int32, data, flags uint32) input {
	var in input
	in.typ = inputMouse
	*(*mouseInput)(unsafe.Pointer(&in.u)) = mouseInput{dx: dx, dy: dy, data: data, flags: flags}
	return in
}

func keyEvent(vk, scan uint16, flags uint32) input {
	var in input
	in.typ = inputKeyboard
	*(*keybdInput)(unsafe.Pointer(&in.u)) = keybdInput{vk: vk, scan: scan, flags: flags}
	return in
}

func isExtendedKey(vk uint16) bool {
	switch vk {
	case VK_PRIOR, VK_NEXT, VK_END, VK_HOME, VK_LEFT, VK_UP, VK_RIGHT, VK_DOWN,
		VK_INSERT, VK_DELETE, VK_LWIN, VK_SNAPSHOT:
		return true
	}
	return false
}

// buildInputs translates an InputEvent into the SendInput batch that
// performs it. It is pure: nothing is sent.
func buildInputs(ev InputEvent, virtual Rect) ([]input, error) {
	moveTo := func() (input, error) {
		ax, ay, err := ToAbsolute(ev.X, ev.Y, virtual)
		if err != nil {
			return input{}, err
		}
		return mouseEvent(ax, ay, 0, mouseMove|mouseAbsolute|mouseVirtualDesk), nil
	}
	switch ev.Kind {
	case "move":
		m, err := moveTo()
		if err != nil {
			return nil, err
		}
		return []input{m}, nil
	case "click", "mousedown", "mouseup":
		down, up, err := buttonFlags(ev.Button)
		if err != nil {
			return nil, err
		}
		m, err := moveTo()
		if err != nil {
			return nil, err
		}
		switch ev.Kind {
		case "mousedown":
			return []input{m, mouseEvent(0, 0, 0, down)}, nil
		case "mouseup":
			return []input{m, mouseEvent(0, 0, 0, up)}, nil
		}
		ins := []input{m, mouseEvent(0, 0, 0, down), mouseEvent(0, 0, 0, up)}
		if ev.Double {
			ins = append(ins, mouseEvent(0, 0, 0, down), mouseEvent(0, 0, 0, up))
		}
		return ins, nil
	case "scroll":
		if ev.Delta == 0 {
			return nil, fmt.Errorf("desktop: scroll delta is zero")
		}
		m, err := moveTo()
		if err != nil {
			return nil, err
		}
		return []input{m, mouseEvent(0, 0, uint32(int32(ev.Delta*wheelDelta)), mouseWheel)}, nil
	case "type":
		if ev.Text == "" {
			return nil, fmt.Errorf("desktop: type requires text")
		}
		var ins []input
		for _, u := range utf16.Encode([]rune(ev.Text)) {
			ins = append(ins, keyEvent(0, u, keyUnicode), keyEvent(0, u, keyUnicode|keyUp))
		}
		return ins, nil
	case "keydown", "keyup":
		if ev.Scan == 0 {
			return nil, fmt.Errorf("desktop: %s requires a scan code", ev.Kind)
		}
		f := uint32(keyScancode)
		if ev.Ext {
			f |= keyExtended
		}
		if ev.Kind == "keyup" {
			f |= keyUp
		}
		return []input{keyEvent(0, ev.Scan, f)}, nil
	case "key":
		vks, err := ParseKeys(ev.Keys)
		if err != nil {
			return nil, err
		}
		flags := func(vk uint16, up uint32) uint32 {
			if isExtendedKey(vk) {
				up |= keyExtended
			}
			return up
		}
		var ins []input
		for _, vk := range vks {
			ins = append(ins, keyEvent(vk, 0, flags(vk, 0)))
		}
		for i := len(vks) - 1; i >= 0; i-- {
			ins = append(ins, keyEvent(vks[i], 0, flags(vks[i], keyUp)))
		}
		return ins, nil
	}
	return nil, fmt.Errorf("desktop: unknown input kind %q", ev.Kind)
}

func buttonFlags(b string) (down, up uint32, err error) {
	switch b {
	case "", "left":
		return mouseLeftDown, mouseLeftUp, nil
	case "right":
		return mouseRightDown, mouseRightUp, nil
	case "middle":
		return mouseMiddleDown, mouseMiddleUp, nil
	}
	return 0, 0, fmt.Errorf("desktop: unknown button %q", b)
}
