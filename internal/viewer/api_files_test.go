package viewer

import (
	"crypto/sha256"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/testenv"
)

func fileHdr(base string) map[string]string { return map[string]string{"Origin": base} }

func jsonBody(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestFilesAPI_ListMkdirRename(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("hello"), 0o644)
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)

	resp, body := do(t, "GET", base+"/api/fs/astrorig/list?path="+url.QueryEscape(dir), cookie, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("list: %d %s", resp.StatusCode, body)
	}
	var es []struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		Size  int64  `json:"size"`
		IsDir bool   `json:"is_dir"`
	}
	if err := json.Unmarshal([]byte(body), &es); err != nil || len(es) != 2 {
		t.Fatalf("entries: %v %s", err, body)
	}
	seen := map[string]bool{}
	for _, e := range es {
		seen[e.Name] = e.IsDir
		if e.Name == "b.txt" && e.Size != 5 {
			t.Errorf("size %d", e.Size)
		}
	}
	if isDir, ok := seen["sub"]; !ok || !isDir || seen["b.txt"] {
		t.Fatalf("entries: %s", body)
	}

	// An empty folder lists as [], not null.
	empty := filepath.Join(dir, "sub")
	if _, body = do(t, "GET", base+"/api/fs/astrorig/list?path="+url.QueryEscape(empty), cookie, "", nil); strings.TrimSpace(body) != "[]" {
		t.Fatalf("empty list: %q", body)
	}

	newDir := filepath.Join(dir, "made", "deep")
	if resp, body = do(t, "POST", base+"/api/fs/astrorig/mkdir", cookie, jsonBody(map[string]string{"path": newDir}), fileHdr(base)); resp.StatusCode != 200 {
		t.Fatalf("mkdir: %d %s", resp.StatusCode, body)
	}
	if fi, err := os.Stat(newDir); err != nil || !fi.IsDir() {
		t.Fatalf("folder not created: %v", err)
	}

	from, to := filepath.Join(dir, "b.txt"), filepath.Join(dir, "c.txt")
	if resp, body = do(t, "POST", base+"/api/fs/astrorig/rename", cookie, jsonBody(map[string]string{"from": from, "to": to}), fileHdr(base)); resp.StatusCode != 200 {
		t.Fatalf("rename: %d %s", resp.StatusCode, body)
	}
	if _, err := os.Stat(to); err != nil {
		t.Fatalf("renamed file missing: %v", err)
	}
	if _, err := os.Stat(from); err == nil {
		t.Fatal("old name still there")
	}
	// Renaming onto an existing name must not overwrite it.
	os.WriteFile(from, []byte("other"), 0o644)
	if resp, _ = do(t, "POST", base+"/api/fs/astrorig/rename", cookie, jsonBody(map[string]string{"from": from, "to": to}), fileHdr(base)); resp.StatusCode < 400 {
		t.Fatalf("rename onto existing: %d", resp.StatusCode)
	}
	if b, _ := os.ReadFile(to); string(b) != "hello" {
		t.Fatalf("existing file was overwritten: %q", b)
	}

	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/fs/astrorig/list", ""},                                // no path
		{"GET", "/api/fs/astrorig/list?path=relative", ""},                  // not absolute (node refuses)
		{"GET", "/api/fs/bad%20name/list?path=" + url.QueryEscape(dir), ""}, // invalid machine
		{"POST", "/api/fs/astrorig/mkdir", `{}`},
		{"POST", "/api/fs/astrorig/rename", `{"from":"x"}`},
	} {
		if resp, body := do(t, c.method, base+c.path, cookie, c.body, fileHdr(base)); resp.StatusCode < 400 {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
	// Mutations need the page's own origin.
	if resp, _ := do(t, "POST", base+"/api/fs/astrorig/mkdir", cookie, jsonBody(map[string]string{"path": filepath.Join(dir, "evil")}), nil); resp.StatusCode != 403 {
		t.Fatalf("no origin: %d", resp.StatusCode)
	}
}

func TestFilesAPI_Disks(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	resp, body := do(t, "GET", base+"/api/fs/astrorig/disks", cookie, "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(strings.TrimSpace(body), "[") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestFilesAPI_DeleteNeedsConfirm(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	dir := t.TempDir()
	f := filepath.Join(dir, "keep.txt")
	os.WriteFile(f, []byte("x"), 0o644)
	tree := filepath.Join(dir, "tree")
	os.MkdirAll(filepath.Join(tree, "a"), 0o755)
	os.WriteFile(filepath.Join(tree, "a", "1.txt"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(tree, "2.txt"), []byte("2"), 0o644)

	for _, body := range []string{
		jsonBody(map[string]any{"path": f}),
		jsonBody(map[string]any{"path": f, "confirm": false}),
		jsonBody(map[string]any{"path": f, "recursive": true}),
	} {
		resp, out := do(t, "POST", base+"/api/fs/astrorig/delete", cookie, body, fileHdr(base))
		if resp.StatusCode != 400 || !strings.Contains(out, "confirm_required") {
			t.Fatalf("%s: %d %s", body, resp.StatusCode, out)
		}
	}
	if _, err := os.Stat(f); err != nil {
		t.Fatalf("file deleted without confirm: %v", err)
	}

	if resp, out := do(t, "POST", base+"/api/fs/astrorig/delete", cookie, jsonBody(map[string]any{"path": f, "confirm": true}), fileHdr(base)); resp.StatusCode != 200 {
		t.Fatalf("delete: %d %s", resp.StatusCode, out)
	}
	if _, err := os.Stat(f); err == nil {
		t.Fatal("file still there")
	}

	// A folder with content needs recursive; the dialog shows how many files /count finds below it.
	resp, out := do(t, "GET", base+"/api/fs/astrorig/count?path="+url.QueryEscape(tree), cookie, "", nil)
	var cnt struct {
		Count int `json:"count"`
	}
	if resp.StatusCode != 200 || json.Unmarshal([]byte(out), &cnt) != nil || cnt.Count != 2 {
		t.Fatalf("count: %d %s", resp.StatusCode, out)
	}
	if resp, _ = do(t, "POST", base+"/api/fs/astrorig/delete", cookie, jsonBody(map[string]any{"path": tree, "confirm": true}), fileHdr(base)); resp.StatusCode < 400 {
		t.Fatalf("non-recursive delete of a full folder: %d", resp.StatusCode)
	}
	if resp, out = do(t, "POST", base+"/api/fs/astrorig/delete", cookie, jsonBody(map[string]any{"path": tree, "recursive": true, "confirm": true}), fileHdr(base)); resp.StatusCode != 200 {
		t.Fatalf("recursive delete: %d %s", resp.StatusCode, out)
	}
	if _, err := os.Stat(tree); err == nil {
		t.Fatal("folder still there")
	}
}

func sha(t *testing.T, p string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestFilesAPI_CopyBetweenNodes(t *testing.T) {
	ns := testenv.Group(t, "astrorig", "workpc")
	_, u, _, _ := startServer(t, ns[0].Cfg, true)
	base, cookie := session(t, u)

	srcDir, dstDir := t.TempDir(), t.TempDir()
	data := []byte(strings.Repeat("M42 frame ", 20000))
	file := filepath.Join(srcDir, "M42.fits")
	os.WriteFile(file, data, 0o644)
	folder := filepath.Join(srcDir, "LIGHT")
	os.MkdirAll(filepath.Join(folder, "x"), 0o755)
	os.WriteFile(filepath.Join(folder, "1.fits"), []byte("one"), 0o644)
	os.WriteFile(filepath.Join(folder, "x", "2.fits"), []byte("two"), 0o644)

	start := func(src, dstMachine, dst string) (jobs.Job, int, string) {
		body := jsonBody(map[string]any{
			"from": map[string]string{"machine": "astrorig", "path": src},
			"to":   map[string]string{"machine": dstMachine, "dir": dst},
		})
		resp, out := do(t, "POST", base+"/api/copy", cookie, body, fileHdr(base))
		var j jobs.Job
		_ = json.Unmarshal([]byte(out), &j)
		return j, resp.StatusCode, out
	}
	waitDone := func(machine, id string) jobs.Job {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			_, out := do(t, "GET", base+"/api/jobs?machines=astrorig,"+machine, cookie, "", nil)
			var js []jobs.Job
			if err := json.Unmarshal([]byte(out), &js); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			for _, j := range js {
				if j.ID == id && j.Machine == machine && j.State != jobs.StateQueued && j.State != jobs.StateRunning {
					return j
				}
			}
		}
		t.Fatalf("job %s/%s did not finish", machine, id)
		return jobs.Job{}
	}

	j, code, out := start(file, "workpc", dstDir)
	if code != 200 || j.ID == "" || j.Machine != "workpc" || j.Spec.Pull == nil || j.Spec.Pull.SourceMachine != "astrorig" {
		t.Fatalf("copy: %d %s", code, out)
	}
	if done := waitDone("workpc", j.ID); done.State != jobs.StateDone {
		t.Fatalf("job: %+v", done)
	}
	if sha(t, filepath.Join(dstDir, "M42.fits")) != sha256.Sum256(data) {
		t.Fatal("file differs after copy")
	}

	// A folder lands inside the destination folder, under its own name.
	j, code, out = start(folder, "workpc", dstDir)
	if code != 200 {
		t.Fatalf("copy folder: %d %s", code, out)
	}
	if done := waitDone("workpc", j.ID); done.State != jobs.StateDone {
		t.Fatalf("job: %+v", done)
	}
	for rel, want := range map[string]string{"1.fits": "one", filepath.Join("x", "2.fits"): "two"} {
		if b, err := os.ReadFile(filepath.Join(dstDir, "LIGHT", rel)); err != nil || string(b) != want {
			t.Fatalf("LIGHT/%s: %q %v", rel, b, err)
		}
	}

	// Within one machine it is the same kind of job.
	same := t.TempDir()
	j, code, out = start(file, "astrorig", same)
	if code != 200 || j.Machine != "astrorig" {
		t.Fatalf("same-machine copy: %d %s", code, out)
	}
	if done := waitDone("astrorig", j.ID); done.State != jobs.StateDone {
		t.Fatalf("job: %+v", done)
	}
	if sha(t, filepath.Join(same, "M42.fits")) != sha256.Sum256(data) {
		t.Fatal("same-machine copy differs")
	}

	// Merged list: newest first.
	_, out = do(t, "GET", base+"/api/jobs?machines=astrorig,workpc", cookie, "", nil)
	var js []jobs.Job
	if err := json.Unmarshal([]byte(out), &js); err != nil || len(js) != 3 {
		t.Fatalf("jobs: %v %s", err, out)
	}
	for i := 1; i < len(js); i++ {
		if js[i].Created.After(js[i-1].Created) {
			t.Fatalf("not newest first: %v then %v", js[i-1].Created, js[i].Created)
		}
	}
}

func TestFilesAPI_CopyRejects(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o644)
	cp := func(m, src, dm, dst string) int {
		resp, _ := do(t, "POST", base+"/api/copy", cookie, jsonBody(map[string]any{
			"from": map[string]string{"machine": m, "path": src}, "to": map[string]string{"machine": dm, "dir": dst}}), fileHdr(base))
		return resp.StatusCode
	}
	for name, code := range map[string]int{
		"folder into itself":     cp("astrorig", filepath.Join(dir, "a"), "astrorig", filepath.Join(dir, "a", "b")),
		"folder onto itself":     cp("astrorig", filepath.Join(dir, "a"), "astrorig", dir),
		"file into its own dir":  cp("astrorig", filepath.Join(dir, "f.txt"), "astrorig", dir),
		"bad machine":            cp("../x", dir, "astrorig", dir),
		"empty path":             cp("astrorig", "", "astrorig", dir),
		"unknown source machine": cp("nosuchpc", dir, "astrorig", dir),
		"missing source":         cp("astrorig", filepath.Join(dir, "gone"), "astrorig", dir),
	} {
		if code < 400 || code == 404 {
			t.Errorf("%s: %d", name, code)
		}
	}
}

// A pull between two nodes reports real progress while it runs and its final
// totals when it is done.
func TestJobProgress_PullBetweenNodes(t *testing.T) {
	ns := testenv.Group(t, "astrorig", "workpc")
	src, dst := t.TempDir(), t.TempDir()
	const size = 3 << 20
	os.WriteFile(filepath.Join(src, "big.bin"), make([]byte, size), 0o644)
	spec := jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "astrorig", SourcePath: filepath.Join(src, "big.bin"), DestPath: dst,
		LimitBps: 1 << 20, Recursive: true,
	}}
	c := ns[1].Peer("workpc")
	j, err := c.SubmitJob(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	var mid *jobs.Progress
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		got, err := c.Job(t.Context(), j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == jobs.StateRunning && got.Progress != nil && got.Progress.BytesDone > 0 && got.Progress.BytesDone < size {
			mid = got.Progress
			break
		}
		if got.State == jobs.StateDone {
			break
		}
	}
	if mid == nil || mid.BytesTotal != size {
		t.Fatalf("no progress seen while running: %+v", mid)
	}
	done, err := c.WaitJob(t.Context(), j.ID)
	if err != nil || done.State != jobs.StateDone {
		t.Fatalf("done: %+v %v", done, err)
	}
	if p := done.Progress; p == nil || p.BytesDone != size || p.BytesTotal != size || p.FilesDone != 1 || p.FilesTotal != 1 {
		t.Fatalf("final progress: %+v", done.Progress)
	}
}

func TestFilesAPI_CancelJob(t *testing.T) {
	ns := testenv.Group(t, "astrorig", "workpc")
	_, u, _, _ := startServer(t, ns[0].Cfg, true)
	base, cookie := session(t, u)
	src, dst := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(src, "big.bin"), make([]byte, 8<<20), 0o644)
	c := ns[1].Peer("workpc")
	j, err := c.SubmitJob(t.Context(), jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "astrorig", SourcePath: filepath.Join(src, "big.bin"), DestPath: dst, LimitBps: 256 << 10, Recursive: true}})
	if err != nil {
		t.Fatal(err)
	}
	if resp, _ := do(t, "POST", base+"/api/jobs/workpc/not-an-id/cancel", cookie, "", fileHdr(base)); resp.StatusCode != 400 {
		t.Fatalf("bad id: %d", resp.StatusCode)
	}
	if resp, body := do(t, "POST", base+"/api/jobs/workpc/"+j.ID+"/cancel", cookie, "", fileHdr(base)); resp.StatusCode != 200 {
		t.Fatalf("cancel: %d %s", resp.StatusCode, body)
	}
	done, err := c.WaitJob(t.Context(), j.ID)
	if err != nil || done.State != jobs.StateCancelled {
		t.Fatalf("job: %+v %v", done, err)
	}
}

func TestFilesAPI_CopyFolderOntoExistingNeedsMerge(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	src, dst := t.TempDir(), t.TempDir()
	folder := filepath.Join(src, "LIGHT")
	os.MkdirAll(folder, 0o755)
	os.WriteFile(filepath.Join(folder, "1.fits"), []byte("new"), 0o644)
	os.MkdirAll(filepath.Join(dst, "LIGHT"), 0o755)
	os.WriteFile(filepath.Join(dst, "LIGHT", "1.fits"), []byte("old"), 0o644)
	post := func(merge bool) (int, string) {
		resp, out := do(t, "POST", base+"/api/copy", cookie, jsonBody(map[string]any{
			"from":  map[string]string{"machine": "astrorig", "path": folder},
			"to":    map[string]string{"machine": "astrorig", "dir": dst},
			"merge": merge}), fileHdr(base))
		return resp.StatusCode, out
	}
	code, out := post(false)
	if code != 409 || !strings.Contains(out, `"exists"`) || !strings.Contains(out, "LIGHT already exists on astrorig") {
		t.Fatalf("without merge: %d %s", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "LIGHT", "1.fits")); string(b) != "old" {
		t.Fatalf("destination touched before confirming: %q", b)
	}
	if jobs, _ := n.Peer("astrorig").Jobs(t.Context()); len(jobs) != 0 {
		t.Fatalf("a job was submitted: %d", len(jobs))
	}
	if code, out = post(true); code != 200 {
		t.Fatalf("with merge: %d %s", code, out)
	}
	// A folder whose target does not exist yet needs no confirmation.
	os.RemoveAll(filepath.Join(dst, "LIGHT"))
	if code, out = post(false); code != 200 {
		t.Fatalf("fresh target: %d %s", code, out)
	}
}
