//go:build windows

package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// waitDelay bounds how long Wait waits for the output pipes after the
// process exits (grandchildren may hold them open); like exec.Cmd.WaitDelay.
var waitDelay = 5 * time.Second

// assignToJob is injectable so tests can exercise the tree-kill fallback.
var assignToJob = windows.AssignProcessToJobObject

func (wts) StartUser(spec UserSpec) (UserProcess, error) {
	tok, app, env, err := userLaunch(spec.Argv, spec.Cwd, spec.Env)
	if err != nil {
		return nil, err
	}
	defer tok.Close()

	nul, err := openNul()
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(nul)
	outR, outW, err := inheritablePipe()
	if err != nil {
		return nil, err
	}
	defer outW.Close() // the child has its own copy once started
	errR, errW, err := inheritablePipe()
	if err != nil {
		outR.Close()
		return nil, err
	}
	defer errW.Close()

	std := [3]windows.Handle{nul, windows.Handle(outW.Fd()), windows.Handle(errW.Fd())}
	pi, err := createAsUser(tok, launch{
		app: app, argv: spec.Argv, cwd: spec.Cwd, env: env, std: &std,
		flags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW,
	})
	if err != nil {
		outR.Close()
		errR.Close()
		return nil, err
	}

	p := &userProc{pid: int(pi.ProcessId), process: pi.Process, readers: [2]*os.File{outR, errR}, copied: make(chan struct{})}
	// The job lets Kill end the whole tree. Without KILL_ON_JOB_CLOSE:
	// closing it leaves deliberate survivors running. A job must be in the
	// same session as its processes, so assigning a user-session child to
	// our session-0 job can fail; Kill then walks the process tree instead.
	if job, err := windows.CreateJobObject(nil, nil); err == nil {
		if assignToJob(job, pi.Process) == nil {
			p.job = job
		} else {
			windows.CloseHandle(job)
		}
	}
	p.treeKillFallback = p.job == 0
	if p.treeKillFallback && spec.Logf != nil {
		spec.Logf("rc: exec as user: job object unavailable (cross-session), using process-tree kill (pid %d)", p.pid)
	}
	_, err = windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)
	if err != nil {
		windows.TerminateProcess(pi.Process, 1)
		p.Close() // also closes the read ends
		return nil, fmt.Errorf("session: resume %s: %w", app, err)
	}

	p.gates = [2]*gate{{w: spec.Stdout}, {w: spec.Stderr}}
	var wg sync.WaitGroup
	for i, r := range p.readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer r.Close()
			io.Copy(p.gates[i], r) // ends at EOF, or with an error once Close closes r
		}()
	}
	go func() { wg.Wait(); close(p.copied) }()
	return p, nil
}

// openNul opens NUL as an inheritable stdin.
func openNul() (windows.Handle, error) {
	name, _ := windows.UTF16PtrFromString("NUL")
	sa := &windows.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		sa, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, fmt.Errorf("session: open NUL: %w", err)
	}
	return h, nil
}

// inheritablePipe returns a pipe whose write end the child can inherit.
func inheritablePipe() (r, w *os.File, err error) {
	r, w, err = os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("session: pipe: %w", err)
	}
	if err := windows.SetHandleInformation(windows.Handle(w.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		r.Close()
		w.Close()
		return nil, nil, fmt.Errorf("session: pipe: %w", err)
	}
	return r, w, nil
}

// gate forwards output to w until shut; afterwards (and after a write
// error) output is drained and dropped, so the child never blocks on a full
// pipe. Each gate has a single writer goroutine. shut never waits: a write
// already in flight when Wait gives up may still finish, but no new write
// reaches w after shut.
type gate struct {
	w   io.Writer
	off atomic.Bool
}

func (g *gate) Write(b []byte) (int, error) {
	if g.w == nil || g.off.Load() {
		return len(b), nil
	}
	if _, err := g.w.Write(b); err != nil {
		g.off.Store(true)
	}
	return len(b), nil
}

func (g *gate) shut() { g.off.Store(true) }

type userProc struct {
	pid     int
	process windows.Handle
	job     windows.Handle // 0: not in a job
	// treeKillFallback is set when the process is not in a job; Kill then
	// walks the process tree (killTree).
	treeKillFallback bool
	readers          [2]*os.File // stdout, stderr read ends; closed by the copiers or Close
	gates            [2]*gate
	copied           chan struct{} // closed when both output copiers are done

	waitOnce sync.Once
	code     int
	waitErr  error

	mu     sync.Mutex
	closed bool
}

func (p *userProc) Pid() int { return p.pid }

func (p *userProc) Wait() (int, error) {
	p.waitOnce.Do(func() {
		p.code = -1
		if _, err := windows.WaitForSingleObject(p.process, windows.INFINITE); err != nil {
			p.waitErr = fmt.Errorf("session: wait: %w", err)
			return
		}
		var code uint32
		if err := windows.GetExitCodeProcess(p.process, &code); err != nil {
			p.waitErr = fmt.Errorf("session: exit code: %w", err)
			return
		}
		p.code = int(code)
		select {
		case <-p.copied:
		case <-time.After(waitDelay):
			for _, g := range p.gates {
				g.shut()
			}
		}
	})
	return p.code, p.waitErr
}

var errClosed = errors.New("session: process handle closed")

func (p *userProc) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errClosed
	}
	if p.treeKillFallback {
		return killTree(p.process, p.pid)
	}
	return windows.TerminateJobObject(p.job, 1)
}

func (p *userProc) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	// Closing a pipe cancels a pending read (CancelIoEx), so copiers stuck
	// behind grandchildren that still hold the write ends exit now. Closing
	// an already closed reader just returns an error, ignored.
	for _, r := range p.readers {
		r.Close()
	}
	if p.job != 0 {
		windows.CloseHandle(p.job)
	}
	windows.CloseHandle(p.process)
}
