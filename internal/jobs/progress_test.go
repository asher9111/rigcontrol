package jobs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestProgress_VisibleWhileRunningAndKeptAtEnd(t *testing.T) {
	reported, release := make(chan struct{}), make(chan struct{})
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		out.SetProgress(Progress{BytesDone: 10, BytesTotal: 40, FilesDone: 1, FilesTotal: 2})
		close(reported)
		<-release
		out.SetProgress(Progress{BytesDone: 40, BytesTotal: 40, FilesDone: 2, FilesTotal: 2})
		return 0, nil, nil
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	j, err := m.Submit(pullSpec(), "t")
	if err != nil {
		t.Fatal(err)
	}
	if j.Progress != nil {
		t.Fatalf("progress before any report: %+v", j.Progress)
	}
	<-reported
	got, _ := m.Get(j.ID)
	if got.State != StateRunning || got.Progress == nil || *got.Progress != (Progress{BytesDone: 10, BytesTotal: 40, FilesDone: 1, FilesTotal: 2}) {
		t.Fatalf("running job: %+v", got)
	}
	// A snapshot is a copy: later updates do not change it.
	close(release)
	final := wait(t, m, j.ID)
	if got.Progress.BytesDone != 10 {
		t.Fatalf("snapshot changed: %+v", got.Progress)
	}
	if final.Progress == nil || final.Progress.BytesDone != 40 || final.Progress.FilesDone != 2 {
		t.Fatalf("final: %+v", final.Progress)
	}
	b, _ := json.Marshal(final)
	if !strings.Contains(string(b), `"progress":{"bytes_done":40,"bytes_total":40,"files_done":2,"files_total":2}`) {
		t.Fatalf("json: %s", b)
	}
	if b, _ := json.Marshal(Job{}); strings.Contains(string(b), "progress") {
		t.Fatalf("empty progress must be omitted: %s", b)
	}
}
