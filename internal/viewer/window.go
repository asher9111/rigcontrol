package viewer

// Window shows the viewer page in a native window and blocks until it closes.
type Window interface {
	Run(url, title string, w, h int) error
}
