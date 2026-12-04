package cli

import "testing"

func TestHumanSize(t *testing.T) {
	for _, c := range []struct {
		n    uint64
		want string
	}{
		{0, "0 B"}, {999, "999 B"}, {1000, "1.0 kB"}, {4_200_000, "4.2 MB"},
		{312_000_000_000, "312 GB"}, {1_800_000_000_000, "1.8 TB"}, {999_990_000_000, "1.0 TB"},
	} {
		if got := humanSize(c.n); got != c.want {
			t.Errorf("humanSize(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}
