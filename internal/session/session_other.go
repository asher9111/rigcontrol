//go:build !windows

package session

type unsupported struct{}

// NewWTS returns a Launcher whose methods all return ErrUnsupported.
func NewWTS() Launcher { return unsupported{} }

func (unsupported) StartUser(UserSpec) (UserProcess, error)   { return nil, ErrUnsupported }
func (unsupported) StartAsUser([]string, string) (int, error) { return 0, ErrUnsupported }

// SpawnAgent returns ErrUnsupported.
func SpawnAgent(string, []string) (int, uint32, error) { return 0, 0, ErrUnsupported }

// ActiveSession reports no session.
func ActiveSession() (uint32, bool) { return 0, false }

// UserLoggedIn reports nobody logged in.
func UserLoggedIn() bool { return false }
