//go:build !windows

package clipboard

// Get is unsupported off Windows.
func Get() (string, error) { return "", ErrUnsupported }

// Set is unsupported off Windows.
func Set(string) error { return ErrUnsupported }
