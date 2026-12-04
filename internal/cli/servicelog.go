package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	serviceLogName = "service.log"
	serviceLogMax  = 1 << 20
	serviceLogKeep = 3
)

// serviceLog is the plain-text log of service mode, where stderr goes
// nowhere. It rotates at max bytes keeping keep files in total
// (service.log, service.1.log, ...). It is safe for concurrent use.
type serviceLog struct {
	mu   sync.Mutex
	dir  string
	max  int64
	keep int
	f    *os.File
	size int64
}

func openServiceLog(dir string, max int64, keep int) (*serviceLog, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	l := &serviceLog{dir: dir, max: max, keep: keep}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *serviceLog) path(i int) string {
	if i == 0 {
		return filepath.Join(l.dir, serviceLogName)
	}
	return filepath.Join(l.dir, fmt.Sprintf("service.%d.log", i))
}

func (l *serviceLog) open() error {
	f, err := os.OpenFile(l.path(0), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, fi.Size()
	return nil
}

// Write implements io.Writer. A write never fails the caller's logging.
func (l *serviceLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return len(b), nil
	}
	if l.size > 0 && l.size+int64(len(b)) > l.max {
		l.rotate()
		if l.f == nil {
			return len(b), nil
		}
	}
	n, _ := l.f.Write(b)
	l.size += int64(n)
	return len(b), nil
}

func (l *serviceLog) rotate() {
	l.f.Close()
	l.f = nil
	os.Remove(l.path(l.keep - 1))
	for i := l.keep - 2; i >= 1; i-- {
		os.Rename(l.path(i), l.path(i+1))
	}
	if l.keep > 1 {
		os.Rename(l.path(0), l.path(1))
	} else {
		os.Remove(l.path(0))
	}
	_ = l.open()
}

func (l *serviceLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
