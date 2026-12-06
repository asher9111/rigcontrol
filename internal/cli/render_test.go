package cli

import "testing"

func TestHumanSize(t *testing.T) {
	for _, c := range []struct {
		n    uint64
		want string
	}{
		// Powers of 1024, labelled KB/MB/GB like Windows Explorer and the viewer.
		{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KB"}, {4_404_019, "4.2 MB"},
		{8_408_710_656, "7.8 GB"}, // the viewer showed this transfer as 7.8 GB, rc as 8.4 GB
		{335_007_449_088, "312 GB"}, {1_979_120_929_996, "1.8 TB"},
		{1_099_506_000_000, "1.0 TB"}, // just under 1 TiB rounds up to the next unit, not "1024 GB"
	} {
		if got := humanSize(c.n); got != c.want {
			t.Errorf("humanSize(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}
