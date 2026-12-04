//go:build windows

package desktop

import "testing"

func TestBuildInputs_MouseDownUp(t *testing.T) {
	cases := []struct {
		kind, button string
		flag         uint32
	}{
		{"mousedown", "", mouseLeftDown},
		{"mousedown", "left", mouseLeftDown},
		{"mouseup", "left", mouseLeftUp},
		{"mousedown", "right", mouseRightDown},
		{"mouseup", "right", mouseRightUp},
		{"mousedown", "middle", mouseMiddleDown},
		{"mouseup", "middle", mouseMiddleUp},
	}
	for _, c := range cases {
		ins, err := buildInputs(InputEvent{Kind: c.kind, Button: c.button, X: 5, Y: 5}, virt)
		if err != nil {
			t.Fatalf("%s/%s: %v", c.kind, c.button, err)
		}
		if len(ins) != 2 {
			t.Fatalf("%s/%s: %d inputs, want 2", c.kind, c.button, len(ins))
		}
		if m := ins[0].mouse(); m.flags != mouseMove|mouseAbsolute|mouseVirtualDesk {
			t.Errorf("%s/%s: first flags = %#x, want absolute move", c.kind, c.button, m.flags)
		}
		if m := ins[1].mouse(); m.flags != c.flag {
			t.Errorf("%s/%s: button flags = %#x, want %#x", c.kind, c.button, m.flags, c.flag)
		}
	}
	if _, err := buildInputs(InputEvent{Kind: "mousedown", Button: "x1"}, virt); err == nil {
		t.Error("unknown button should error")
	}
}

func TestBuildInputs_ScanCodeExtendedKeyUp(t *testing.T) {
	ins, err := buildInputs(InputEvent{Kind: "keydown", Scan: 0x1E}, virt)
	if err != nil || len(ins) != 1 {
		t.Fatalf("keydown: %v %d", err, len(ins))
	}
	if k := ins[0].key(); k.vk != 0 || k.scan != 0x1E || k.flags != keyScancode {
		t.Errorf("keydown = %+v", k)
	}
	ins, err = buildInputs(InputEvent{Kind: "keyup", Scan: 0x4B, Ext: true}, virt)
	if err != nil || len(ins) != 1 {
		t.Fatalf("keyup: %v %d", err, len(ins))
	}
	if k := ins[0].key(); k.scan != 0x4B || k.flags != keyScancode|keyExtended|keyUp {
		t.Errorf("keyup ext = %+v", k)
	}
	for _, kind := range []string{"keydown", "keyup"} {
		if _, err := buildInputs(InputEvent{Kind: kind}, virt); err == nil {
			t.Errorf("%s with scan 0 should error", kind)
		}
	}
}
