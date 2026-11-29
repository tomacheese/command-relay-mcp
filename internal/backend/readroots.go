package backend

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ParseReadRoots parses the semicolon-separated COMMAND_READ_ROOTS value.
// Every entry must be an absolute path to an existing directory; an invalid
// entry is an error rather than being skipped, so a typo cannot silently
// widen or shrink the sandbox's read scope.
func ParseReadRoots(raw string) ([]string, error) {
	var roots []string
	for _, entry := range strings.Split(raw, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !filepath.IsAbs(entry) {
			return nil, fmt.Errorf("COMMAND_READ_ROOTS entry %q is not an absolute path", entry)
		}
		info, err := os.Stat(entry)
		if err != nil {
			return nil, fmt.Errorf("COMMAND_READ_ROOTS entry %q: %w", entry, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("COMMAND_READ_ROOTS entry %q is not a directory", entry)
		}
		roots = append(roots, filepath.Clean(entry))
	}
	return roots, nil
}

type grantState struct {
	Roots []string `json:"roots"`
}

// LoadGrantState reads the roots the Agent granted on a previous run. A
// missing file is an empty state. A corrupt file also yields no roots plus an
// error, which the caller only logs: grants are idempotent, so starting from
// an empty state is safe.
func LoadGrantState(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state grantState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("grant state %s is corrupt: %w", path, err)
	}
	return state.Roots, nil
}

// SaveGrantState records the roots currently granted.
func SaveGrantState(path string, roots []string) error {
	if roots == nil {
		roots = []string{}
	}
	data, err := json.Marshal(grantState{Roots: roots})
	if err != nil {
		return err
	}
	// Written beside the target and renamed so a crash cannot leave a
	// truncated file that would make a later run forget what it granted.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// StaleGrants returns the previously granted roots that are no longer
// desired and must be revoked. Desired roots are always (re)granted by the
// caller, because a grant is idempotent and the recorded state may be stale.
// Paths compare case-insensitively after cleaning, as on Windows.
func StaleGrants(prev, desired []string) []string {
	key := func(p string) string { return strings.ToLower(filepath.Clean(p)) }
	want := make(map[string]bool, len(desired))
	for _, p := range desired {
		want[key(p)] = true
	}
	var stale []string
	for _, p := range prev {
		if !want[key(p)] {
			stale = append(stale, p)
		}
	}
	return stale
}
