//go:build windows

package desktop

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"runtime"
	"testing"
	"unsafe"
)

var virt = Rect{X: -1920, Y: 0, W: 3840, H: 1080}

func TestInputSize(t *testing.T) {
	if runtime.GOARCH == "amd64" && unsafe.Sizeof(input{}) != 40 {
		t.Fatalf("sizeof(input) = %d, want 40", unsafe.Sizeof(input{}))
	}
}

func TestBuildInputs_ClickRightDouble(t *testing.T) {
	ins, err := buildInputs(InputEvent{Kind: "click", X: 0, Y: 0, Button: "right", Double: true}, virt)
	if err != nil {
		t.Fatal(err)
	}
	if len(ins) != 5 {
		t.Fatalf("got %d events, want 5 (move + 2x down/up)", len(ins))
	}
	m := ins[0].mouse()
	if ins[0].typ != inputMouse || m.flags != mouseMove|mouseAbsolute|mouseVirtualDesk {
		t.Fatalf("event 0 = %+v", m)
	}
	if m.dx != 32776 { // 1920*65535/3839
		t.Errorf("abs x = %d", m.dx)
	}
	wantFlags := []uint32{mouseRightDown, mouseRightUp, mouseRightDown, mouseRightUp}
	for i, w := range wantFlags {
		if got := ins[i+1].mouse().flags; got != w {
			t.Errorf("event %d flags = %#x, want %#x", i+1, got, w)
		}
	}
	single, err := buildInputs(InputEvent{Kind: "click", X: 5, Y: 5, Button: "left"}, virt)
	if err != nil || len(single) != 3 {
		t.Fatalf("single click: %v len %d", err, len(single))
	}
	if single[1].mouse().flags != mouseLeftDown || single[2].mouse().flags != mouseLeftUp {
		t.Error("left click flags wrong")
	}
	mid, _ := buildInputs(InputEvent{Kind: "click", X: 5, Y: 5, Button: "middle"}, virt)
	if mid[1].mouse().flags != mouseMiddleDown {
		t.Error("middle flags wrong")
	}
}

func TestBuildInputs_MoveScrollErrors(t *testing.T) {
	ins, err := buildInputs(InputEvent{Kind: "move", X: -1920, Y: 0}, virt)
	if err != nil || len(ins) != 1 || ins[0].mouse().dx != 0 {
		t.Fatalf("move: %v %+v", err, ins)
	}
	ins, err = buildInputs(InputEvent{Kind: "scroll", X: 10, Y: 10, Delta: -3}, virt)
	if err != nil || len(ins) != 2 {
		t.Fatalf("scroll: %v len %d", err, len(ins))
	}
	w := ins[1].mouse()
	if w.flags != mouseWheel || int32(w.data) != -360 {
		t.Errorf("wheel = %+v", w)
	}
	bad := []InputEvent{
		{Kind: "bogus"},
		{Kind: "click", X: 0, Y: 0, Button: "fourth"},
		{Kind: "type", Text: ""},
		{Kind: "move", X: 99999, Y: 0},
		{Kind: "scroll", X: 0, Y: 0, Delta: 0},
		{Kind: "key", Keys: ""},
	}
	for _, ev := range bad {
		if _, err := buildInputs(ev, virt); err == nil {
			t.Errorf("%+v: expected error", ev)
		}
	}
}

func TestBuildInputs_TypeUnicodeSurrogates(t *testing.T) {
	ins, err := buildInputs(InputEvent{Kind: "type", Text: "°Ж😀"}, virt)
	if err != nil {
		t.Fatal(err)
	}
	units := []uint16{0x00B0, 0x0416, 0xD83D, 0xDE00}
	if len(ins) != 8 {
		t.Fatalf("got %d events, want 8", len(ins))
	}
	for i, u := range units {
		d, up := ins[2*i].key(), ins[2*i+1].key()
		if ins[2*i].typ != inputKeyboard || d.vk != 0 || d.scan != u || d.flags != keyUnicode {
			t.Errorf("down %d = %+v", i, d)
		}
		if up.scan != u || up.flags != keyUnicode|keyUp {
			t.Errorf("up %d = %+v", i, up)
		}
	}
}

func TestBuildInputs_KeyReleaseOrder(t *testing.T) {
	ins, err := buildInputs(InputEvent{Kind: "key", Keys: "ctrl+shift+left"}, virt)
	if err != nil {
		t.Fatal(err)
	}
	type ev struct {
		vk    uint16
		up    bool
		extnd bool
	}
	want := []ev{
		{VK_CONTROL, false, false}, {VK_SHIFT, false, false}, {VK_LEFT, false, true},
		{VK_LEFT, true, true}, {VK_SHIFT, true, false}, {VK_CONTROL, true, false},
	}
	if len(ins) != len(want) {
		t.Fatalf("got %d events", len(ins))
	}
	for i, w := range want {
		k := ins[i].key()
		if k.vk != w.vk || (k.flags&keyUp != 0) != w.up || (k.flags&keyExtended != 0) != w.extnd {
			t.Errorf("event %d = %+v, want %+v", i, k, w)
		}
	}
}

func skipUnlessDesktop(t *testing.T) {
	if os.Getenv("RC_DESKTOP_TESTS") != "1" {
		t.Skip("set RC_DESKTOP_TESTS=1 to run real-desktop tests")
	}
}

func TestLocal_MonitorsCoverVirtualDesktop(t *testing.T) {
	skipUnlessDesktop(t)
	d := NewLocal()
	mons, err := d.Monitors(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(mons) == 0 {
		t.Fatal("no monitors")
	}
	v := virtualRect()
	minX, minY, maxX, maxY := mons[0].Rect.X, mons[0].Rect.Y, 0, 0
	primaries := 0
	for i, m := range mons {
		t.Logf("monitor %d: %+v", i, m)
		if m.Index != i {
			t.Errorf("index %d at position %d", m.Index, i)
		}
		if m.Primary {
			primaries++
		}
		minX, minY = min(minX, m.Rect.X), min(minY, m.Rect.Y)
		maxX, maxY = max(maxX, m.Rect.X+m.Rect.W), max(maxY, m.Rect.Y+m.Rect.H)
	}
	if primaries != 1 {
		t.Errorf("primaries = %d", primaries)
	}
	if got := (Rect{minX, minY, maxX - minX, maxY - minY}); got != v {
		t.Errorf("monitor bounding box %+v != virtual %+v", got, v)
	}
}

func TestLocal_ScreenshotSizeMatchesRect(t *testing.T) {
	skipUnlessDesktop(t)
	d := NewLocal()
	mons, err := d.Monitors(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, idx := range []int{-1, 0} {
		data, rect, err := d.Screenshot(context.Background(), idx)
		if err != nil {
			t.Fatalf("monitor %d: %v", idx, err)
		}
		want := virtualRect()
		if idx == 0 {
			want = mons[0].Rect
		}
		if rect != want {
			t.Errorf("monitor %d: rect %+v, want %+v", idx, rect, want)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("monitor %d: decode: %v", idx, err)
		}
		if b := img.Bounds(); b.Dx() != rect.W || b.Dy() != rect.H {
			t.Errorf("monitor %d: png %v, rect %+v", idx, b, rect)
		}
	}
	if _, _, err := d.Screenshot(context.Background(), 999); err == nil {
		t.Error("expected error for bad monitor index")
	}
}
