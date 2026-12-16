package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

const (
	unitName = "command-relay-agent.service"
	// defaultHistoryDBEnvLine is the template's HISTORY_DB_PATH default,
	// kept when the installer's environment does not set one. A test checks
	// that the template still contains it.
	defaultHistoryDBEnvLine = "Environment=HISTORY_DB_PATH=%S/command-relay-agent/history.db"
)

// unitDir is where a systemd user manager reads user units. A relative
// XDG_CONFIG_HOME is ignored, as the XDG specification requires.
func unitDir(home, xdgConfigHome string) string {
	config := filepath.Join(home, ".config")
	if filepath.IsAbs(xdgConfigHome) {
		config = xdgConfigHome
	}
	return filepath.Join(config, "systemd", "user")
}

func binDir(home string) string { return filepath.Join(home, ".local", "bin") }

// dropInDir is where `systemctl --user edit` keeps overrides; a stale one
// would silently override the rendered unit.
func dropInDir(unitDir string) string { return filepath.Join(unitDir, unitName+".d") }

func rejectArgs(cmd string, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("unexpected argument %q for %s", args[0], cmd)
	}
	return nil
}

// renderUnit returns the template with its Environment= lines replaced by
// the Agent settings found in environ. Everything else in the template is
// passed through, so the shipped unit stays the single source of truth.
func renderUnit(template string, environ []string) (string, error) {
	present, err := presentServiceEnv(environ)
	if err != nil {
		return "", err
	}
	var block []string
	for _, key := range serviceEnvKeys {
		value := present[key]
		if value == "" {
			if key == "HISTORY_DB_PATH" {
				block = append(block, defaultHistoryDBEnvLine)
			}
			continue
		}
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return "", fmt.Errorf("%s contains a control character", key)
		}
		block = append(block, fmt.Sprintf(`Environment="%s=%s"`, key, systemdEscape(value)))
	}

	var out []string
	inserted := false
	for _, line := range strings.Split(template, "\n") {
		if !strings.HasPrefix(line, "Environment=") {
			out = append(out, line)
			continue
		}
		if !inserted {
			out = append(out, block...)
			inserted = true
		}
	}
	if !inserted {
		return "", errors.New("unit template has no Environment= line")
	}
	return strings.Join(out, "\n"), nil
}

// stateDir is the directory systemd creates for StateDirectory=command-relay-agent
// in a user manager. A relative XDG_STATE_HOME is ignored, as the XDG
// specification requires.
func stateDir(home, xdgStateHome string) string {
	state := filepath.Join(home, ".local", "state")
	if filepath.IsAbs(xdgStateHome) {
		state = xdgStateHome
	}
	return filepath.Join(state, installDirName)
}

// parseUnitEnv returns the Environment= settings of a unit as renderUnit
// writes them: quoted `"KEY=value"` entries (reversing systemdEscape) and the
// template's unquoted `KEY=value` ones. A later line wins.
func parseUnitEnv(unit string) map[string]string {
	env := map[string]string{}
	for _, line := range strings.Split(unit, "\n") {
		entry, ok := strings.CutPrefix(line, "Environment=")
		if !ok {
			continue
		}
		if quoted, ok := strings.CutPrefix(entry, `"`); ok {
			entry = systemdUnescape(strings.TrimSuffix(quoted, `"`))
		}
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env
}

func systemdUnescape(v string) string {
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`, `%%`, `%`).Replace(v)
}

// systemdEscape quotes a value for Environment="...": backslash and double
// quote are escaped and % is doubled so it is not read as a specifier.
func systemdEscape(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(v)
}
