//go:build !windows

package update

import "errors"

// LaunchDetached is not supported off Windows (there is no service to swap).
func LaunchDetached(string, []string) error {
	return errors.New("update: not supported on this platform")
}
