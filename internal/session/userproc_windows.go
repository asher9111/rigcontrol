//go:build windows

package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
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

	p := &userProc{pid: int(pi.ProcessId), process: pi.Process, copied: make(chan struct{})}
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
	_, err = windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)
	if err != nil {
		windows.TerminateProcess(pi.Process, 1)
		p.Close()
		outR.Close()
		errR.Close()
		return nil, fmt.Errorf("session: resume %s: %w", app, err)
	}

	p.gates = [2]*gate{{w: spec.Stdout}, {w: spec.Stderr}}
	var wg sync.WaitGroup
	for i, r := range []*os.File{outR, errR} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer r.Close()
			io.Copy(p.gates[i], r)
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
// pipe and nothing reaches w once Wait has returned.
type gate struct {
	mu  sync.Mutex
	w   io.Writer
	off bool
}

func (g *gate) Write(b []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.off || g.w == nil {
		return len(b), nil
	}
	if _, err := g.w.Write(b); err != nil {
		g.off = true
	}
	return len(b), nil
}

func (g *gate) shut() {
	g.mu.Lock()
	g.off = true
	g.mu.Unlock()
}

type userProc struct {
	pid     int
	process windows.Handle
	job     windows.Handle // 0: not in a job
	// treeKillFallback is set when the process is not in a job; Kill then
	// walks the process tree (killTree).
	treeKillFallback bool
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
	if p.job != 0 {
		windows.CloseHandle(p.job)
	}
	windows.CloseHandle(p.process)
}
