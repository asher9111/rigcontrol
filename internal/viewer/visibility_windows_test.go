//go:build windows

package viewer

import "testing"

func TestVisibilityAfterSize(t *testing.T) {
	cases := []struct {
		kind            uintptr
		visible, change bool
	}{
		{sizeMinimized, false, true},
		{sizeRestored, true, true},
		{sizeMaximized, true, true},
		{3, false, false}, // SIZE_MAXSHOW
		{4, false, false}, // SIZE_MAXHIDE
	}
	for _, c := range cases {
		if v, ch := visibilityAfterSize(c.kind); v != c.visible || ch != c.change {
			t.Errorf("kind %d: (%v,%v), want (%v,%v)", c.kind, v, ch, c.visible, c.change)
		}
	}
}

func TestChromiumOf_NoWebView(t *testing.T) {
	if c := chromiumOf(nil); c != nil {
		t.Fatal("nil WebView gave a browser")
	}
}
