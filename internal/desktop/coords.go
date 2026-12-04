package desktop

import "fmt"

// ToAbsolute converts a virtual-desktop pixel to SendInput absolute
// coordinates (0..65535) for MOUSEEVENTF_VIRTUALDESK.
func ToAbsolute(x, y int, virtual Rect) (ax, ay int32, err error) {
	if virtual.W <= 0 || virtual.H <= 0 {
		return 0, 0, fmt.Errorf("desktop: empty virtual desktop %dx%d", virtual.W, virtual.H)
	}
	if x < virtual.X || x >= virtual.X+virtual.W || y < virtual.Y || y >= virtual.Y+virtual.H {
		return 0, 0, fmt.Errorf("desktop: point (%d,%d) is outside the virtual desktop (%d,%d %dx%d)",
			x, y, virtual.X, virtual.Y, virtual.W, virtual.H)
	}
	scale := func(v, size int) int32 {
		if size == 1 {
			return 0
		}
		return int32(int64(v) * 65535 / int64(size-1))
	}
	return scale(x-virtual.X, virtual.W), scale(y-virtual.Y, virtual.H), nil
}
