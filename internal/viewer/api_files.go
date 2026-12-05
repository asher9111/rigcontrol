package viewer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/jobs"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/xfer"
)

const (
	maxJobMachines = 32
	maxJobsListed  = 200
	jobsTimeout    = 5 * time.Second
	countLimit     = 100000 // the delete dialog stops counting here
)

var jobIDRe = regexp.MustCompile(`^[0-9a-f]{1,32}$`)

// registerFiles adds the file manager's routes.
func (s *Server) registerFiles() {
	s.mux.HandleFunc("/api/fs/{m}/disks", methods(map[string]http.HandlerFunc{"GET": s.getDisks}))
	s.mux.HandleFunc("/api/fs/{m}/list", methods(map[string]http.HandlerFunc{"GET": s.getList}))
	s.mux.HandleFunc("/api/fs/{m}/count", methods(map[string]http.HandlerFunc{"GET": s.getCount}))
	s.mux.HandleFunc("/api/fs/{m}/mkdir", methods(map[string]http.HandlerFunc{"POST": s.postMkdir}))
	s.mux.HandleFunc("/api/fs/{m}/rename", methods(map[string]http.HandlerFunc{"POST": s.postRename}))
	s.mux.HandleFunc("/api/fs/{m}/delete", methods(map[string]http.HandlerFunc{"POST": s.postDelete}))
	s.mux.HandleFunc("/api/copy", methods(map[string]http.HandlerFunc{"POST": s.postCopy}))
	s.mux.HandleFunc("/api/jobs", methods(map[string]http.HandlerFunc{"GET": s.getAllJobs}))
	s.mux.HandleFunc("/api/jobs/{m}/{id}/cancel", methods(map[string]http.HandlerFunc{"POST": s.postCancelJob}))
}

// decodeBody reads a small JSON request body, answering 400 on failure.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return false
	}
	return true
}

func badPath(w http.ResponseWriter, what string) {
	writeErr(w, http.StatusBadRequest, "bad_request", what+" is required")
}

func (s *Server) getList(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if p == "" {
		badPath(w, "path")
		return
	}
	es, err := s.node.Client(m).List(r.Context(), p, fsops.ListOptions{})
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	if es == nil {
		es = []fsops.Entry{}
	}
	writeJSON(w, http.StatusOK, es)
}

// getCount counts the files below a folder (for the delete dialog), at every
// depth, up to countLimit.
func (s *Server) getCount(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if p == "" {
		badPath(w, "path")
		return
	}
	es, err := s.node.Client(m).List(r.Context(), p, fsops.ListOptions{Recursive: true})
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	n, more := len(es), false
	if n > countLimit {
		n, more = countLimit, true
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": n, "more": more})
}

func (s *Server) postMkdir(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Path == "" {
		badPath(w, "path")
		return
	}
	if err := s.node.Client(m).Mkdir(r.Context(), in.Path); err != nil {
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) postRename(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.From == "" || in.To == "" {
		badPath(w, "from and to")
		return
	}
	if err := s.node.Client(m).Move(r.Context(), in.From, in.To); err != nil {
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) postDelete(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
		Confirm   bool   `json:"confirm"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Path == "" {
		badPath(w, "path")
		return
	}
	if !in.Confirm {
		writeErr(w, http.StatusBadRequest, "confirm_required", `delete needs "confirm": true`)
		return
	}
	if err := s.node.Client(m).Remove(r.Context(), in.Path, in.Recursive); err != nil {
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// sepOf is the path separator of a remote path: backslash for Windows paths
// (drive letter, UNC or any backslash), else slash.
func sepOf(p string) string {
	if strings.Contains(p, `\`) || (len(p) >= 2 && p[1] == ':') {
		return `\`
	}
	return "/"
}

func joinPath(dir, name string) string {
	sep := sepOf(dir)
	return strings.TrimRight(dir, `/\`) + sep + name
}

// baseName is the last element of a path with either separator.
func baseName(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func parentOf(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[:i]
	}
	return ""
}

// norm makes two spellings of one path comparable (slashes, case, trailing).
func norm(p string) string {
	return strings.ToLower(strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/"))
}

func within(p, dir string) bool {
	p, dir = norm(p), norm(dir)
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// postCopy starts a copy exactly like `rc cp`: a pull job on the destination
// machine. A file goes into the destination folder; a folder is copied to a
// folder of its own name inside it (like a file manager), not poured into it.
func (s *Server) postCopy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From struct {
			Machine string `json:"machine"`
			Path    string `json:"path"`
		} `json:"from"`
		To struct {
			Machine string `json:"machine"`
			Dir     string `json:"dir"`
		} `json:"to"`
		// Merge confirms copying a folder into one of the same name that exists.
		Merge bool `json:"merge"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if !rpath.ValidName(in.From.Machine) || !rpath.ValidName(in.To.Machine) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid machine name")
		return
	}
	if in.From.Path == "" || in.To.Dir == "" {
		badPath(w, "from.path and to.dir")
		return
	}
	ent, err := s.node.Client(in.From.Machine).Stat(r.Context(), in.From.Path)
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	dst := in.To.Dir
	if ent.IsDir {
		dst = joinPath(dst, baseName(in.From.Path))
	}
	if strings.EqualFold(in.From.Machine, in.To.Machine) {
		// Copying a thing onto itself, or a folder into itself, is never what
		// anyone meant (and a folder into itself would not end).
		if ent.IsDir && within(dst, in.From.Path) || !ent.IsDir && norm(parentOf(in.From.Path)) == norm(in.To.Dir) {
			writeErr(w, http.StatusBadRequest, "same_location", "That would copy it onto itself; pick another folder.")
			return
		}
	}
	if ent.IsDir && !in.Merge {
		// Copying into an existing folder merges: same size and date is skipped,
		// anything else is overwritten. The page asks first.
		_, err := s.node.Client(in.To.Machine).Stat(r.Context(), dst)
		var pe *peerapi.Error
		switch {
		case err == nil:
			writeErr(w, http.StatusConflict, "exists", baseName(in.From.Path)+" already exists on "+in.To.Machine+".")
			return
		case !errors.As(err, &pe) || pe.Code != peerapi.CodeNotFound:
			WriteNodeErr(w, err)
			return
		}
	}
	j, err := xfer.Copy(r.Context(), s.node, rpathOf(in.From.Machine, in.From.Path), in.To.Machine, dst, xfer.Options{})
	if err != nil {
		var me *xfer.MachineError
		if errors.As(err, &me) {
			err = me.Err
		}
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func rpathOf(machine, path string) rpath.Path { return rpath.Path{Machine: machine, Path: path} }

// getAllJobs merges the jobs of ?machines=a,b newest first. A machine that
// does not answer is left out and named in X-Failed-Machines; when none
// answers the request fails.
func (s *Server) getAllJobs(w http.ResponseWriter, r *http.Request) {
	var names []string
	seen := map[string]bool{}
	for _, m := range strings.Split(r.URL.Query().Get("machines"), ",") {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" || seen[m] {
			continue
		}
		if !rpath.ValidName(m) {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid machine name")
			return
		}
		seen[m] = true
		names = append(names, m)
	}
	if len(names) == 0 || len(names) > maxJobMachines {
		writeErr(w, http.StatusBadRequest, "bad_request", "machines must name 1 to 32 machines")
		return
	}
	type result struct {
		js  []*jobs.Job
		err error
	}
	res := make([]result, len(names))
	var wg sync.WaitGroup
	for i, m := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), jobsTimeout)
			defer cancel()
			res[i].js, res[i].err = s.node.Client(m).Jobs(ctx)
		}()
	}
	wg.Wait()
	all := []*jobs.Job{}
	var failed []string
	var firstErr error
	for i, rs := range res {
		if rs.err != nil {
			failed = append(failed, names[i])
			if firstErr == nil {
				firstErr = rs.err
			}
			continue
		}
		all = append(all, rs.js...)
	}
	if len(failed) == len(names) {
		WriteNodeErr(w, firstErr)
		return
	}
	sort.SliceStable(all, func(i, k int) bool { return all[i].Created.After(all[k].Created) })
	if len(all) > maxJobsListed {
		all = all[:maxJobsListed]
	}
	if len(failed) > 0 {
		w.Header().Set("X-Failed-Machines", strings.Join(failed, ","))
	}
	writeJSON(w, http.StatusOK, all)
}

func (s *Server) postCancelJob(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !jobIDRe.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid job id")
		return
	}
	j, err := s.node.Client(m).CancelJob(r.Context(), id)
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}
