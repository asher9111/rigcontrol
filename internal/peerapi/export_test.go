package peerapi

// SetAfterOpenHook installs the test hook and returns a restore function.
func SetAfterOpenHook(f func(path string)) (restore func()) {
	old := afterOpenHook
	afterOpenHook = f
	return func() { afterOpenHook = old }
}
