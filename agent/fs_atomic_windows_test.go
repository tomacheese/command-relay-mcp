package agent

// Windows keeps no POSIX permission bits, so the mode assertion is skipped there.
func runtimeHonorsPermissionBits() bool { return false }
