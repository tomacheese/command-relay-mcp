package selfupdate

import (
	"os"
	"strings"
)

const failedVersionSuffix = ".failed-version"

// markFailedVersion records that an update to version was rolled back. A
// restarted previous version would otherwise find the same release again and
// repeat the update, failure and rollback forever.
func markFailedVersion(target, version string) error {
	return os.WriteFile(target+failedVersionSuffix, []byte(version), 0o600)
}

func clearFailedVersion(target string) {
	_ = os.Remove(target + failedVersionSuffix)
}

// failedVersionBlocks reports whether an earlier update of the binary at
// target to the release tag was rolled back. A newer release has a different
// tag and is not blocked.
func failedVersionBlocks(target, tag string) bool {
	data, err := os.ReadFile(target + failedVersionSuffix)
	return err == nil && strings.TrimSpace(string(data)) == normalizeVersion(tag)
}
