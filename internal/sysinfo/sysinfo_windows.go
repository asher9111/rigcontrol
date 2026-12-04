//go:build windows

package sysinfo

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modWtsapi32 = windows.NewLazySystemDLL("wtsapi32.dll")

	procGetTickCount64       = modKernel32.NewProc("GetTickCount64")
	procGetSystemTimes       = modKernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = modKernel32.NewProc("GlobalMemoryStatusEx")
	procK32GetProcessMemInfo = modKernel32.NewProc("K32GetProcessMemoryInfo")
	procWTSQuerySessionInfoW = modWtsapi32.NewProc("WTSQuerySessionInformationW")
	procIsProcessCritical    = modKernel32.NewProc("IsProcessCritical")
	procWTSFreeMemory        = modWtsapi32.NewProc("WTSFreeMemory")
)

const (
	cpuSampleGap   = 250 * time.Millisecond
	wtsUserName    = 5
	wtsDomainName  = 7
	stillActive    = 259
	noSession      = 0xFFFFFFFF
	pidIdle        = 0
	pidSystem      = 4
	errInvalidParm = windows.ERROR_INVALID_PARAMETER
)

type system struct{}

// New returns the Windows System implementation.
func New() System { return system{} }

type memoryStatusEx struct {
	Length                  uint32
	MemoryLoad              uint32
	TotalPhys, AvailPhys    uint64
	TotalPage, AvailPage    uint64
	TotalVirtual, AvailVirt uint64
	AvailExtVirtual         uint64
}

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func ft(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }

func systemTimes() (idle, kernel, user uint64, err error) {
	var i, k, u windows.Filetime
	r, _, e := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	if r == 0 {
		return 0, 0, 0, fmt.Errorf("GetSystemTimes: %w", e)
	}
	return ft(i), ft(k), ft(u), nil
}

func (system) Info(ctx context.Context) (Info, error) {
	var in Info
	in.OS = "windows"
	if v := windows.RtlGetVersion(); v != nil {
		in.Version = fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
	}
	in.Hostname, _ = os.Hostname()
	tick, _, _ := procGetTickCount64.Call()
	in.Uptime = time.Duration(tick) * time.Millisecond

	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	if r, _, e := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r == 0 {
		return in, fmt.Errorf("GlobalMemoryStatusEx: %w", e)
	}
	in.RAMTotal = ms.TotalPhys
	in.RAMUsed = ms.TotalPhys - ms.AvailPhys

	i1, k1, u1, err := systemTimes()
	if err != nil {
		return in, err
	}
	select {
	case <-ctx.Done():
		return in, ctx.Err()
	case <-time.After(cpuSampleGap):
	}
	i2, k2, u2, err := systemTimes()
	if err != nil {
		return in, err
	}
	if total := (k2 - k1) + (u2 - u1); total > 0 {
		load := 100 * (1 - float64(i2-i1)/float64(total))
		in.CPULoad = min(100, max(0, load))
	}
	in.LoggedInUser = consoleUser()
	return in, nil
}

func wtsString(session uint32, class uint32) string {
	var buf *uint16
	var n uint32
	r, _, _ := procWTSQuerySessionInfoW.Call(0, uintptr(session), uintptr(class),
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 || buf == nil {
		return ""
	}
	defer procWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
	return windows.UTF16PtrToString(buf)
}

func consoleUser() string {
	s := windows.WTSGetActiveConsoleSessionId()
	if s == noSession {
		return ""
	}
	user := wtsString(s, wtsUserName)
	if user == "" {
		return ""
	}
	if dom := wtsString(s, wtsDomainName); dom != "" {
		return dom + `\` + user
	}
	return user
}

func (system) Processes(ctx context.Context, nameFilter string) ([]Process, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	filter := strings.ToLower(nameFilter)
	var out []Process
	pe := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		name := windows.UTF16ToString(pe.ExeFile[:])
		if filter != "" && !strings.Contains(strings.ToLower(name), filter) {
			continue
		}
		p := Process{PID: int(pe.ProcessID), Name: name}
		fillDetails(&p)
		out = append(out, p)
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return nil, fmt.Errorf("process enumeration: %w", err)
	}
	return out, nil
}

// fillDetails is best effort: inaccessible fields stay zero.
func fillDetails(p *Process) {
	if p.PID == pidIdle {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(p.PID))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	var cr, ex, kr, us windows.Filetime
	if windows.GetProcessTimes(h, &cr, &ex, &kr, &us) == nil {
		p.Started = time.Unix(0, cr.Nanoseconds())
		p.CPUSeconds = float64(ft(kr)+ft(us)) / 1e7
	}
	var pmc processMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	if r, _, _ := procK32GetProcessMemInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r != 0 {
		p.MemBytes = uint64(pmc.WorkingSetSize)
	}
	var tok windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) == nil {
		defer tok.Close()
		if tu, err := tok.GetTokenUser(); err == nil {
			if acct, dom, _, err := tu.User.Sid.LookupAccount(""); err == nil {
				p.User = dom + `\` + acct
			}
		}
	}
}

// checkKillPID rejects out-of-range and protected PIDs before any handle is opened.
func checkKillPID(pid int) error {
	if pid < 0 || int64(pid) > math.MaxUint32 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	if pid == pidIdle || pid == pidSystem || pid == os.Getpid() {
		return fmt.Errorf("%w: pid %d", ErrProtected, pid)
	}
	return nil
}

func (system) Kill(ctx context.Context, pid int) error {
	if err := checkKillPID(pid); err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if err == errInvalidParm {
			return fmt.Errorf("%w: pid %d", ErrNotFound, pid)
		}
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	// Terminating a critical process (csrss, wininit, ...) bug-checks the machine.
	var critical int32
	if r, _, _ := procIsProcessCritical.Call(uintptr(h), uintptr(unsafe.Pointer(&critical))); r == 0 || critical != 0 {
		return fmt.Errorf("%w: pid %d is critical or could not be verified", ErrProtected, pid)
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		// A process that already exited (handle still open elsewhere) reports access denied.
		var code uint32
		if windows.GetExitCodeProcess(h, &code) == nil && code != stillActive {
			return fmt.Errorf("%w: pid %d", ErrNotFound, pid)
		}
		return fmt.Errorf("terminate process %d: %w", pid, err)
	}
	return nil
}
