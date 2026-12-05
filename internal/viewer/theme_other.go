//go:build !windows

package viewer

// SystemThemeLight has no system setting to read off Windows: light.
func SystemThemeLight() (bool, error) { return true, nil }
