package desktop

import (
	"errors"
	"net/url"
	"testing"
)

func TestMonitorFromQuery(t *testing.T) {
	for _, tc := range []struct {
		q    string
		want int
		ok   bool
	}{
		{"", -1, true},
		{"monitor=-1", -1, true},
		{"monitor=2", 2, true},
		{"monitor=-2", 0, false},
		{"monitor=x", 0, false},
	} {
		q, _ := url.ParseQuery(tc.q)
		got, err := MonitorFromQuery(q)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%q: %d, %v", tc.q, got, err)
		}
		if err != nil && (!errors.Is(err, ErrBadRequest) || err.Error() != "monitor must be -1 or a monitor index") {
			t.Errorf("%q: err = %v", tc.q, err)
		}
	}
}

func TestThumbnailWidthFromQuery(t *testing.T) {
	for _, tc := range []struct {
		q    string
		want int
		ok   bool
	}{
		{"", ThumbnailDefaultWidth, true},
		{"maxw=64", 64, true},
		{"maxw=1920", 1920, true},
		{"maxw=63", 0, false},
		{"maxw=1921", 0, false},
		{"maxw=wide", 0, false},
	} {
		q, _ := url.ParseQuery(tc.q)
		got, err := ThumbnailWidthFromQuery(q)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%q: %d, %v", tc.q, got, err)
		}
		if err != nil && !errors.Is(err, ErrBadRequest) {
			t.Errorf("%q: err = %v, want a bad request", tc.q, err)
		}
	}
}
