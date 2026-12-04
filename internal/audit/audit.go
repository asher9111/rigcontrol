// Package audit is the node's rotated JSON-lines log of peer requests.
package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Event is one audited peer request.
type Event struct {
	Time   time.Time      `json:"time"`
	Peer   string         `json:"peer"`
	PeerFP string         `json:"peer_fp"`
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
	Result string         `json:"result"`
}

// Log appends events to path, rotating at maxBytes and keeping keep files in
// total (the current one plus keep-1 rotated). It is safe for concurrent use.
type Log struct {
	mu     sync.Mutex
	path   string
	max    int64
	keep   int
	f      *os.File
	size   int64
	failed int
	warned bool
	closed bool
}

// Open opens (creating if needed) the log at path.
func Open(path string, maxBytes int64, keep int) (*Log, error) {
	if keep < 1 {
		keep = 1
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	l := &Log{path: path, max: maxBytes, keep: keep}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Log) open() error {
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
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

// Close closes the log file; later writes are dropped.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// Failures reports how many events could not be written.
func (l *Log) Failures() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// Write appends e. It never fails the caller: errors are counted and the
// first one is printed to stderr. A nil Log ignores events.
func (l *Log) Write(e Event) {
	if l == nil {
		return
	}
	b, err := json.Marshal(e)
	if err == nil {
		b = append(b, '\n')
		l.mu.Lock()
		err = l.append(b)
		l.mu.Unlock()
	}
	if err != nil {
		l.fail(err)
	}
}

func (l *Log) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed++
	if !l.warned {
		l.warned = true
		fmt.Fprintf(os.Stderr, "rc: audit log write failed (further failures not shown): %v\n", err)
	}
}

func (l *Log) append(b []byte) error {
	if l.closed {
		return errors.New("audit log closed")
	}
	if l.f == nil {
		if err := l.open(); err != nil {
			return err
		}
	}
	if l.size > 0 && l.size+int64(len(b)) > l.max {
		if err := l.rotate(); err != nil {
			return err
		}
	}
	n, err := l.f.Write(b)
	l.size += int64(n)
	return err
}

func (l *Log) rotated(i int) string {
	ext := filepath.Ext(l.path)
	return strings.TrimSuffix(l.path, ext) + fmt.Sprintf(".%d", i) + ext
}

// rotate shifts audit.N.log up, dropping the oldest, and starts a new file.
func (l *Log) rotate() error {
	err := l.f.Close()
	l.f = nil
	if err != nil {
		return err
	}
	if l.keep == 1 {
		if err := os.Remove(l.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return l.open()
	}
	os.Remove(l.rotated(l.keep - 1))
	for i := l.keep - 2; i >= 1; i-- {
		if err := os.Rename(l.rotated(i), l.rotated(i+1)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.Rename(l.path, l.rotated(1)); err != nil {
		return err
	}
	return l.open()
}

// MaxRead is the most events Read returns (the newest ones).
const MaxRead = 10000

// Read returns events at or after since (all of them when since is zero),
// oldest first, across the current and rotated files, capped to the newest
// MaxRead. Malformed lines are skipped. It does not hold the write lock while
// parsing, so it never delays Write; a file rotated away mid-read is skipped.
func (l *Log) Read(since time.Time) ([]Event, error) {
	if l == nil {
		return nil, nil
	}
	paths := make([]string, 0, l.keep)
	for i := l.keep - 1; i >= 1; i-- {
		paths = append(paths, l.rotated(i))
	}
	paths = append(paths, l.path)
	var out []Event
	for _, p := range paths {
		evs, err := readFile(p, since)
		if err != nil {
			return out, err
		}
		out = append(out, evs...)
		if len(out) > MaxRead {
			out = append([]Event(nil), out[len(out)-MaxRead:]...)
		}
	}
	return out, nil
}

func readFile(p string, since time.Time) ([]Event, error) {
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var e Event
			if json.Unmarshal(line, &e) == nil && !e.Time.Before(since) {
				out = append(out, e)
				if len(out) > 2*MaxRead {
					out = append([]Event(nil), out[len(out)-MaxRead:]...)
				}
			}
		}
		if err != nil {
			break
		}
	}
	return out, nil
}
