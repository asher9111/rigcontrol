package winsvc

import "testing"

func TestAddPathEntry_NoDuplicatesCaseInsensitive(t *testing.T) {
	const dir = `C:\Program Files\RigControl`
	cases := []struct{ path, want string }{
		{``, dir},
		{`C:\Windows;C:\Windows\System32`, `C:\Windows;C:\Windows\System32;` + dir},
		{`C:\Windows;c:\program files\rigcontrol`, `C:\Windows;c:\program files\rigcontrol`},
		{`C:\Windows;C:\Program Files\RigControl\`, `C:\Windows;C:\Program Files\RigControl\`},
		{`C:\Windows;;C:\Tools;`, `C:\Windows;C:\Tools;` + dir},
		// Unexpanded variables are kept as they are.
		{`%SystemRoot%\system32;%SystemRoot%`, `%SystemRoot%\system32;%SystemRoot%;` + dir},
	}
	for _, c := range cases {
		if got := AddPathEntry(c.path, dir); got != c.want {
			t.Errorf("AddPathEntry(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	// Adding twice is the same as adding once.
	once := AddPathEntry(`C:\Windows`, dir)
	if twice := AddPathEntry(once, dir+`\`); twice != once {
		t.Fatalf("second add changed the path: %q -> %q", once, twice)
	}
	if !HasPathEntry(once, `C:\PROGRAM FILES\RIGCONTROL\`) || HasPathEntry(`C:\Windows`, dir) {
		t.Fatal("HasPathEntry wrong")
	}
}

func TestRemovePathEntry(t *testing.T) {
	const dir = `C:\Program Files\RigControl`
	cases := []struct{ path, want string }{
		{``, ``},
		{dir, ``},
		{`C:\Windows;` + dir, `C:\Windows`},
		{`C:\Windows;c:\program files\rigcontrol\;C:\Tools`, `C:\Windows;C:\Tools`},
		{`C:\Windows;C:\Program Files\RigControl;C:\Tools;C:\PROGRAM FILES\RIGCONTROL`, `C:\Windows;C:\Tools`},
		{`%SystemRoot%;;C:\Tools`, `%SystemRoot%;C:\Tools`},
		// A different folder that merely starts the same way stays.
		{`C:\Program Files\RigControl2;C:\Program Files`, `C:\Program Files\RigControl2;C:\Program Files`},
	}
	for _, c := range cases {
		if got := RemovePathEntry(c.path, dir); got != c.want {
			t.Errorf("RemovePathEntry(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}
