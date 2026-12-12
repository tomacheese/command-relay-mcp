package agent

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestLoadConfig_AppliesSpecDefaults covers the documented defaults
// (finished_process_ttl=1h, stdout/stderr_buffer_bytes=4MiB,
// history_retention=30d) when the corresponding env vars are unset.
func TestLoadConfig_AppliesSpecDefaults(t *testing.T) {
	for _, key := range []string{"DEFAULT_SHELL", "FINISHED_PROCESS_TTL", "HISTORY_RETENTION", "STDOUT_BUFFER_BYTES", "STDERR_BUFFER_BYTES"} {
		os.Unsetenv(key)
	}
	cfg := LoadConfig()
	assertPlatformDefaultShell(t, cfg.DefaultShell)
	if cfg.FinishedProcessTTL != time.Hour {
		t.Fatalf("FinishedProcessTTL = %v, want 1h", cfg.FinishedProcessTTL)
	}
	if cfg.HistoryRetention != 30*24*time.Hour {
		t.Fatalf("HistoryRetention = %v, want 30d", cfg.HistoryRetention)
	}
	if cfg.StdoutBufferBytes != 4<<20 || cfg.StderrBufferBytes != 4<<20 {
		t.Fatalf("buffer sizes = %d/%d, want 4MiB each", cfg.StdoutBufferBytes, cfg.StderrBufferBytes)
	}
}

// TestLoadConfig_ReadsOverridesFromEnv covers that default_shell,
// finished_process_ttl, and history_retention are all configurable via
// environment variables.
func TestLoadConfig_ReadsOverridesFromEnv(t *testing.T) {
	t.Setenv("DEFAULT_SHELL", "/bin/sh -c")
	t.Setenv("FINISHED_PROCESS_TTL", "2h")
	t.Setenv("HISTORY_RETENTION", "168h")

	cfg := LoadConfig()
	if !reflect.DeepEqual(cfg.DefaultShell, []string{"/bin/sh", "-c"}) {
		t.Fatalf("DefaultShell = %v", cfg.DefaultShell)
	}
	if cfg.FinishedProcessTTL != 2*time.Hour {
		t.Fatalf("FinishedProcessTTL = %v, want 2h", cfg.FinishedProcessTTL)
	}
	if cfg.HistoryRetention != 168*time.Hour {
		t.Fatalf("HistoryRetention = %v, want 168h", cfg.HistoryRetention)
	}
}

func TestLoadConfig_AutoUpdateDefaults(t *testing.T) {
	for _, key := range []string{"AUTO_UPDATE_ENABLED", "AUTO_UPDATE_INTERVAL"} {
		os.Unsetenv(key)
	}
	cfg := LoadConfig()
	if !cfg.AutoUpdateEnabled {
		t.Error("AutoUpdateEnabled = false, want true (default)")
	}
	if cfg.AutoUpdateInterval != 6*time.Hour {
		t.Fatalf("AutoUpdateInterval = %v, want 6h", cfg.AutoUpdateInterval)
	}
}

func TestLoadConfig_AutoUpdateOverrides(t *testing.T) {
	t.Setenv("AUTO_UPDATE_ENABLED", "false")
	t.Setenv("AUTO_UPDATE_INTERVAL", "30m")

	cfg := LoadConfig()
	if cfg.AutoUpdateEnabled {
		t.Error("AutoUpdateEnabled = true, want false")
	}
	if cfg.AutoUpdateInterval != 30*time.Minute {
		t.Fatalf("AutoUpdateInterval = %v, want 30m", cfg.AutoUpdateInterval)
	}
}

func captureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var sb strings.Builder
	oldW, oldF := log.Writer(), log.Flags()
	log.SetOutput(&sb)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(oldW); log.SetFlags(oldF) })
	return &sb
}

func TestLoadConfig_BufferBytesRange(t *testing.T) {
	for _, key := range []string{"STDOUT_BUFFER_BYTES", "STDERR_BUFFER_BYTES"} {
		get := func(cfg Config) int {
			if key == "STDOUT_BUFFER_BYTES" {
				return cfg.StdoutBufferBytes
			}
			return cfg.StderrBufferBytes
		}
		for _, tc := range []struct {
			val  string
			want int
			warn bool
		}{
			{"-1", 4 << 20, true},
			{"0", 0, false},
			{"1024", 1024, false},
		} {
			t.Run(key+"="+tc.val, func(t *testing.T) {
				t.Setenv(key, tc.val)
				logs := captureLog(t)
				if got := get(LoadConfig()); got != tc.want {
					t.Fatalf("%s=%s -> %d, want %d", key, tc.val, got, tc.want)
				}
				want := ""
				if tc.warn {
					want = fmt.Sprintf("agent: invalid value for %s=%q, using default 4194304: must be >= 0\n", key, tc.val)
				}
				if logs.String() != want {
					t.Fatalf("log = %q, want %q", logs.String(), want)
				}
			})
		}
	}
}

func TestLoadConfig_DurationsMustBePositive(t *testing.T) {
	for _, d := range []struct {
		key  string
		get  func(Config) time.Duration
		def  time.Duration
		good string
		want time.Duration
	}{
		{"FINISHED_PROCESS_TTL", func(c Config) time.Duration { return c.FinishedProcessTTL }, time.Hour, "2h", 2 * time.Hour},
		{"HISTORY_RETENTION", func(c Config) time.Duration { return c.HistoryRetention }, 30 * 24 * time.Hour, "168h", 168 * time.Hour},
		{"AUTO_UPDATE_INTERVAL", func(c Config) time.Duration { return c.AutoUpdateInterval }, 6 * time.Hour, "30m", 30 * time.Minute},
	} {
		for _, bad := range []string{"-1h", "0s"} {
			t.Run(d.key+"="+bad, func(t *testing.T) {
				t.Setenv(d.key, bad)
				logs := captureLog(t)
				if got := d.get(LoadConfig()); got != d.def {
					t.Fatalf("%s=%s -> %v, want %v", d.key, bad, got, d.def)
				}
				want := fmt.Sprintf("agent: invalid value for %s=%q, using default %s: must be > 0\n", d.key, bad, d.def)
				if logs.String() != want {
					t.Fatalf("log = %q, want %q", logs.String(), want)
				}
			})
		}
		t.Run(d.key+"="+d.good, func(t *testing.T) {
			t.Setenv(d.key, d.good)
			if got := d.get(LoadConfig()); got != d.want {
				t.Fatalf("%s=%s -> %v, want %v", d.key, d.good, got, d.want)
			}
		})
	}
}

func TestLoadConfig_AutoUpdateEnabledParsing(t *testing.T) {
	const invalidLog = "invalid value for AUTO_UPDATE_ENABLED"
	cases := []struct {
		value       string
		want        bool
		wantInvalid bool
	}{
		{"off", false, false}, {"no", false, false}, {"n", false, false}, {"disabled", false, false},
		{"0", false, false}, {"f", false, false}, {"F", false, false}, {"FALSE", false, false},
		{"false", false, false}, {"False", false, false}, {" false", false, false}, {"false ", false, false},
		{"OFF", false, false}, {"No", false, false},
		{"", true, false}, {"   ", true, false}, {"1", true, false}, {"t", true, false},
		{"TRUE", true, false}, {"true", true, false}, {"y", true, false}, {"yes", true, false},
		{"on", true, false}, {"enabled", true, false}, {" On ", true, false},
		{"maybe", false, true}, {"2", false, true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q", tc.value), func(t *testing.T) {
			t.Setenv("AUTO_UPDATE_ENABLED", tc.value)
			var buf bytes.Buffer
			log.SetOutput(&buf)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			if got := LoadConfig().AutoUpdateEnabled; got != tc.want {
				t.Errorf("AutoUpdateEnabled = %t, want %t", got, tc.want)
			}
			wantLines := 0
			if tc.wantInvalid {
				wantLines = 1
			}
			if got := strings.Count(buf.String(), invalidLog); got != wantLines {
				t.Errorf("%q log lines = %d, want %d (log: %q)", invalidLog, got, wantLines, buf.String())
			}
		})
	}
}

func TestLoadConfig_AutoUpdateEnabledUnsetIsEnabled(t *testing.T) {
	t.Setenv("AUTO_UPDATE_ENABLED", "x")
	os.Unsetenv("AUTO_UPDATE_ENABLED")
	if !LoadConfig().AutoUpdateEnabled {
		t.Error("AutoUpdateEnabled = false, want true when unset")
	}
}
