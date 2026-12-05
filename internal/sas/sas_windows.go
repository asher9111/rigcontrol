package sas

import "golang.org/x/sys/windows"

var (
	dll         = windows.NewLazySystemDLL("sas.dll")
	procSendSAS = dll.NewProc("SendSAS")
)

// Send calls SendSAS(FALSE). Windows honours it from a service only when the
// SoftwareSASGeneration policy allows services (rc service install sets it).
// sas.dll is loaded on first use: some editions do not have it.
func Send() error {
	if err := procSendSAS.Find(); err != nil {
		return ErrUnavailable
	}
	// SendSAS returns nothing; it is void.
	procSendSAS.Call(0)
	return nil
}
