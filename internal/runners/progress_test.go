package runners

import (
	"testing"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/transfer"
)

// A job's progress carries the copy speed from "progress" events; file events
// (which carry none) keep the last speed instead of dropping it to 0.
func TestProgressOf_KeepsRateAcrossFileEvents(t *testing.T) {
	p := progressOf(jobs.Progress{}, transfer.Event{Kind: "file_start", BytesTotal: 100, FilesTotal: 2})
	if p != (jobs.Progress{BytesTotal: 100, FilesTotal: 2}) {
		t.Fatalf("start: %+v", p)
	}
	p = progressOf(p, transfer.Event{Kind: "progress", BytesDone: 30, BytesTotal: 100, FilesTotal: 2, RateBps: 5000})
	if p.BytesDone != 30 || p.RateBps != 5000 {
		t.Fatalf("progress: %+v", p)
	}
	p = progressOf(p, transfer.Event{Kind: "file_done", BytesDone: 50, BytesTotal: 100, FilesDone: 1, FilesTotal: 2})
	if p != (jobs.Progress{BytesDone: 50, BytesTotal: 100, FilesDone: 1, FilesTotal: 2, RateBps: 5000}) {
		t.Fatalf("file_done: %+v", p)
	}
	p = progressOf(p, transfer.Event{Kind: "progress", BytesDone: 60, BytesTotal: 100, FilesDone: 1, FilesTotal: 2, RateBps: 0})
	if p.RateBps != 0 {
		t.Fatalf("a stalled copy reports 0: %+v", p)
	}
}
