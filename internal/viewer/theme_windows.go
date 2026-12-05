//go:build windows

package viewer

import "golang.org/x/sys/windows/registry"

// SystemThemeLight reports whether apps use the light theme
// (HKCU\...\Themes\Personalize AppsUseLightTheme; missing means light).
func SystemThemeLight() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return true, nil
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	if err != nil {
		return true, nil
	}
	return v != 0, nil
}
