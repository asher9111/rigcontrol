package rpath

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		in, machine, path string
		wantErr           bool
	}{
		{`C:\x`, "", `C:\x`, false},
		{`C:`, "", `C:`, false},
		{`c:/x`, "", `c:/x`, false},
		{`astrorig:D:\NINA`, "astrorig", `D:\NINA`, false},
		{`AstroRig:D:\a b`, "astrorig", `D:\a b`, false},
		{`nas-1:/data/x`, "nas-1", `/data/x`, false},
		{`.\night`, "", `.\night`, false},
		{`night`, "", `night`, false},
		{`x:foo`, "", `x:foo`, false},
		{`\server\share\x`, "", `\server\share\x`, false},
		{`//server/share/x`, "", `//server/share/x`, false},
		{`sub/dir:file`, "", `sub/dir:file`, false},
		{`astrorig:`, "", "", true},
		{``, "", "", true},
	}
	for _, c := range cases {
		m, p, err := Parse(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("Parse(%q) err=%v wantErr=%v", c.in, err, c.wantErr)
			continue
		}
		if m != c.machine || p != c.path {
			t.Errorf("Parse(%q) = (%q,%q), want (%q,%q)", c.in, m, p, c.machine, c.path)
		}
	}
}

func TestValidName(t *testing.T) {
	for in, want := range map[string]bool{"ab": true, "AstroRig": true, "nas-1": true, "a": false, "my_pc": false, "astro rig": false, "-ab": false, "": false} {
		if got := ValidName(in); got != want {
			t.Errorf("ValidName(%q)=%v want %v", in, got, want)
		}
	}
}
