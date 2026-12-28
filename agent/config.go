package agent

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"command-relay-mcp/internal/version"
)

// Config holds every Agent setting, sourced from environment variables.
type Config struct {
	DeviceID     string
	DeviceSecret string
	GatewayURL   string
	// GatewayURL2 and DeviceSecret2 describe the optional second Gateway.
	// Read them through Gateways, which decides whether they are usable.
	GatewayURL2        string
	DeviceSecret2      string
	DefaultShell       []string // e.g. []string{"/bin/bash", "-lc"} or a PowerShell path on Windows
	StdoutBufferBytes  int
	StderrBufferBytes  int
	FinishedProcessTTL time.Duration
	HistoryRetention   time.Duration
	AgentVersion       string
	AutoUpdateEnabled  bool
	AutoUpdateInterval time.Duration
	// LogFilePath redirects the standard logger to this file when non-empty.
	LogFilePath string
	// AutoUpdateReleasesURL replaces the GitHub "latest release" endpoint when
	// non-empty. It exists so the update path can be tested against a local
	// fixture server.
	AutoUpdateReleasesURL string
	// CommandReadRoots narrows the directories a Windows command_read
	// sandbox may read (semicolon-separated); empty means every fixed drive.
	CommandReadRoots string
}

// LoadConfig reads every Agent setting from the environment, applying
// documented defaults. DeviceID, DeviceSecret, and GatewayURL have no
// default — the caller must validate they were provided (mustEnv in
// agent/cmd/main.go).
func LoadConfig() Config {
	return Config{
		DeviceID:              os.Getenv("DEVICE_ID"),
		DeviceSecret:          os.Getenv("DEVICE_SECRET"),
		GatewayURL:            os.Getenv("GATEWAY_URL"),
		GatewayURL2:           os.Getenv("GATEWAY_URL_2"),
		DeviceSecret2:         os.Getenv("DEVICE_SECRET_2"),
		DefaultShell:          loadDefaultShell(),
		StdoutBufferBytes:     envIntMinOr("STDOUT_BUFFER_BYTES", 0, 4<<20),
		StderrBufferBytes:     envIntMinOr("STDERR_BUFFER_BYTES", 0, 4<<20),
		FinishedProcessTTL:    envPositiveDurationOr("FINISHED_PROCESS_TTL", time.Hour),
		HistoryRetention:      envPositiveDurationOr("HISTORY_RETENTION", 30*24*time.Hour),
		AgentVersion:          version.Version,
		AutoUpdateEnabled:     envBoolOr("AUTO_UPDATE_ENABLED", true),
		AutoUpdateInterval:    envPositiveDurationOr("AUTO_UPDATE_INTERVAL", 6*time.Hour),
		LogFilePath:           os.Getenv("LOG_FILE_PATH"),
		AutoUpdateReleasesURL: os.Getenv("AUTO_UPDATE_RELEASES_URL"),
		CommandReadRoots:      os.Getenv("COMMAND_READ_ROOTS"),
	}
}

// parseShellCommand splits a shell invocation into tokens, e.g.
// "/bin/bash -lc" -> []string{"/bin/bash", "-lc"}. Whitespace separates
// tokens; a double- or single-quoted section groups characters, including
// whitespace, into the current token and the quotes themselves are dropped.
// Backslashes are literal because Windows paths contain them.
func parseShellCommand(s string) ([]string, error) {
	var tokens []string
	var current strings.Builder
	inToken := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				tokens = append(tokens, current.String())
				current.Reset()
				inToken = false
			}
		default:
			current.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in shell command %q", s)
	}
	if inToken {
		tokens = append(tokens, current.String())
	}
	return tokens, nil
}

// loadDefaultShell reads DEFAULT_SHELL, falling back to the platform default
// when it is unset or cannot be parsed.
func loadDefaultShell() []string {
	spec := envOr("DEFAULT_SHELL", defaultShellSpec())
	shell, err := parseShellCommand(spec)
	if err == nil && len(shell) > 0 {
		return shell
	}
	if err == nil {
		err = errors.New("no shell command")
	}
	fallback := defaultShellSpec()
	log.Printf("agent: invalid value for DEFAULT_SHELL=%q, using default %q: %v", spec, fallback, err)
	shell, _ = parseShellCommand(fallback)
	return shell
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envIntMinOr reads an int and falls back to the default when it is unparsable
// or below min: a negative buffer size is meaningless and must not reach the
// output buffers.
func envIntMinOr(key string, min, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err == nil && n < min {
		err = fmt.Errorf("must be >= %d", min)
	}
	if err != nil {
		log.Printf("agent: invalid value for %s=%q, using default %d: %v", key, v, fallback, err)
		return fallback
	}
	return n
}

// envBoolOr reads a boolean opt-out toggle. Surrounding whitespace and letter
// case are ignored; an unset, empty or whitespace-only value returns fallback.
// An unrecognized value is logged and reported as false, never fallback, so a
// typo cannot leave a feature enabled that the operator tried to turn off.
func envBoolOr(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	switch strings.ToLower(v) {
	case "1", "t", "true", "y", "yes", "on", "enabled":
		return true
	case "0", "f", "false", "n", "no", "off", "disabled":
		return false
	}
	log.Printf("agent: invalid value for %s=%q, treating as false", key, v)
	return false
}

// envPositiveDurationOr reads a duration and falls back to the default when it
// is unparsable or not positive: a non-positive retention or TTL would purge
// history and finished output immediately, and a non-positive update interval
// is not a usable period.
func envPositiveDurationOr(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err == nil && d <= 0 {
		err = errors.New("must be > 0")
	}
	if err != nil {
		log.Printf("agent: invalid value for %s=%q, using default %s: %v", key, v, fallback, err)
		return fallback
	}
	return d
}
