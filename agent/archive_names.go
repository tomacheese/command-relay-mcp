package agent

import (
	"fmt"
	"path/filepath"
	"strings"
)

// validateArchiveName checks an archive entry name and returns it without a
// leading "./" or, for a directory, a trailing "/". The packer and the
// extractor both call it, so a tree that downloads always extracts.
// windows adds the rules that only matter on a Windows filesystem; it is a
// parameter so they can be tested on any platform.
func validateArchiveName(name string, isDir, windows bool) (string, error) {
	clean := strings.TrimPrefix(name, "./")
	if isDir {
		clean = strings.TrimSuffix(clean, "/")
	}
	switch {
	case clean == "":
		return "", fmt.Errorf("entry name %q is empty", name)
	case strings.HasPrefix(clean, "/"):
		return "", fmt.Errorf("entry name %q is absolute", name)
	case strings.ContainsRune(clean, '\\'):
		return "", fmt.Errorf("entry name %q contains a backslash", name)
	case strings.ContainsRune(clean, 0):
		return "", fmt.Errorf("entry name %q contains a NUL byte", name)
	case strings.HasSuffix(clean, "/"):
		return "", fmt.Errorf("entry name %q has a trailing slash on a file or an empty element", name)
	case windows && strings.ContainsRune(clean, ':'):
		return "", fmt.Errorf("entry name %q contains a colon", name)
	}
	for _, element := range strings.Split(clean, "/") {
		switch {
		case element == "":
			return "", fmt.Errorf("entry name %q has an empty path element", name)
		case element == "..":
			return "", fmt.Errorf("entry name %q contains a .. element", name)
		case windows && (strings.HasSuffix(element, ".") || strings.HasSuffix(element, " ")):
			return "", fmt.Errorf("entry name %q has an element ending in a dot or a space", name)
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("entry name %q is not a local path", name)
	}
	return clean, nil
}
