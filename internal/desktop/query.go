package desktop

import (
	"net/url"
	"strconv"
)

// MonitorFromQuery parses ?monitor= of the screenshot and thumbnail routes:
// -1 (the default) is the whole virtual desktop, otherwise a monitor index.
// A bad value is an ErrBadRequest.
func MonitorFromQuery(q url.Values) (int, error) {
	v := q.Get("monitor")
	if v == "" {
		return -1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < -1 {
		return 0, badRequest("monitor must be -1 or a monitor index")
	}
	return n, nil
}

// ThumbnailWidthFromQuery parses ?maxw= of the thumbnail routes (default
// ThumbnailDefaultWidth) and checks its range. A bad value is an
// ErrBadRequest.
func ThumbnailWidthFromQuery(q url.Values) (int, error) {
	v := q.Get("maxw")
	if v == "" {
		return ThumbnailDefaultWidth, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, badRequest("maxw must be a number")
	}
	if err := checkThumbnailWidth(n); err != nil {
		return 0, err
	}
	return n, nil
}
