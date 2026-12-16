package agent

import "strings"

// defaultDesktopName is the desktop of the logged-on user's applications. The
// secure desktop (lock screen, logon screen, UAC) is a different one.
const defaultDesktopName = "Default"

// requireDefaultDesktop turns any other input desktop into
// errSecureDesktopActive. A user token cannot open the secure desktop at all,
// but a SYSTEM token can, so input must not rely on that denial.
func requireDefaultDesktop(name string) error {
	if strings.EqualFold(name, defaultDesktopName) {
		return nil
	}
	return errSecureDesktopActive
}
