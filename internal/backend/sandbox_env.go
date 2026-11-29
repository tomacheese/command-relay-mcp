package backend

import (
	"sort"
	"strings"
)

// mergeEnv applies overrides on top of base (KEY=VALUE entries), comparing
// keys case-insensitively as Windows does, and returns the result sorted by
// upper-cased key as a Windows environment block expects. An override keeps
// the casing it was given. A leading "=" belongs to the key, so the
// drive-current-directory variables such as "=C:=C:\" are kept; entries
// without a separator are dropped.
func mergeEnv(base []string, overrides map[string]string) []string {
	merged := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		if entry == "" {
			continue
		}
		idx := strings.Index(entry[1:], "=")
		if idx < 0 {
			continue
		}
		merged[strings.ToUpper(entry[:idx+1])] = entry
	}
	for key, value := range overrides {
		merged[strings.ToUpper(key)] = key + "=" + value
	}
	keys := make([]string, 0, len(merged))
	for upper := range merged {
		keys = append(keys, upper)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, upper := range keys {
		out = append(out, merged[upper])
	}
	return out
}
