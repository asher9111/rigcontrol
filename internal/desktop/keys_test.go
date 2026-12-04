package desktop

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseKeys(t *testing.T) {
	cases := []struct {
		in   string
		want []uint16
	}{
		{"ctrl+s", []uint16{VK_CONTROL, 'S'}},
		{"Ctrl+Shift+Esc", []uint16{VK_CONTROL, VK_SHIFT, VK_ESCAPE}},
		{"win+r", []uint16{VK_LWIN, 'R'}},
		{"f5", []uint16{VK_F1 + 4}},
		{"alt+f4", []uint16{VK_MENU, VK_F1 + 3}},
		{"f24", []uint16{VK_F1 + 23}},
		{"enter", []uint16{VK_RETURN}},
		{"ctrl+7", []uint16{VK_CONTROL, '7'}},
		{"s+ctrl", []uint16{VK_CONTROL, 'S'}},
		{"printscreen", []uint16{VK_SNAPSHOT}},
		{"PgDn", []uint16{VK_NEXT}},
	}
	for _, c := range cases {
		got, err := ParseKeys(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v want %v", c.in, got, c.want)
		}
	}
}

func TestParseKeysErrors(t *testing.T) {
	if _, err := ParseKeys("ctrl+"); err == nil {
		t.Error("ctrl+ should error")
	}
	if _, err := ParseKeys(""); err == nil {
		t.Error("empty should error")
	}
	if _, err := ParseKeys("f25"); err == nil {
		t.Error("f25 should error")
	}
	_, err := ParseKeys("hyper+x")
	if err == nil || !strings.Contains(err.Error(), "hyper") {
		t.Errorf("want error naming hyper, got %v", err)
	}
}
