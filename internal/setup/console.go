package setup

import (
	"errors"
	"strings"
)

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

// ErrOtherUser: the desktop belongs to another account than the one running the setup.
var ErrOtherUser = errors.New("the desktop runs as another user than this setup, so the viewer is left to that user's Start menu")

// checkSameUser refuses to start the viewer for a user other than the one who ran the setup: that user
// would not be allowed to use RigControl on this PC (only the installing account is).
func checkSameUser(setupSID, desktopSID string) error {
	if setupSID == "" || desktopSID == "" || !strings.EqualFold(setupSID, desktopSID) {
		return ErrOtherUser
	}
	return nil
}
