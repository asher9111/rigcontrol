package setup

// Console input mode bits (SetConsoleMode).
const (
	enableInsertMode   = 0x20
	enableQuickEdit    = 0x40
	enableExtendedFlag = 0x80 // needed for the two above to take effect
)

// quietConsoleMode is mode with QuickEdit and Insert off. With QuickEdit on,
// a click in the console window starts a text selection and freezes the
// program until a key is pressed, which looks like a hung setup.
func quietConsoleMode(mode uint32) uint32 {
	return (mode &^ (enableQuickEdit | enableInsertMode)) | enableExtendedFlag
}
