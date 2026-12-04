package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceLog_Rotates(t *testing.T) {
	dir := t.TempDir()
	l, err := openServiceLog(dir, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	line := strings.Repeat("x", 59) + "\n" // two lines per file
	for i := 0; i < 20; i++ {
		l.Write([]byte(line))
	}
	for _, n := range []string{"service.log", "service.1.log", "service.2.log"} {
		fi, err := os.Stat(filepath.Join(dir, n))
		if err != nil || fi.Size() > 100 {
			t.Fatalf("%s: %v %v", n, fi, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "service.3.log")); err == nil {
		t.Fatal("kept more than 3 files")
	}
}
