package selfupdate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// waitStatus polls the controller until pred holds, failing after a bounded wait.
func waitStatus(t *testing.T, c *Controller, pred func(proto.UpdateStatus) bool) proto.UpdateStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s := c.Status(); pred(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for status; last = %+v", c.Status())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func isState(state string) func(proto.UpdateStatus) bool {
	return func(s proto.UpdateStatus) bool { return s.State == state }
}

// startController starts a controller against srv with a long interval, so
// only the initial check and explicit triggers run. executablePath is moved
// to a scratch path so a check can never touch the test binary.
func startController(t *testing.T, apiURL string) *Controller {
	t.Helper()
	orig := executablePath
	scratch := filepath.Join(t.TempDir(), binaryName)
	executablePath = func() (string, error) { return scratch, nil }
	t.Cleanup(func() { executablePath = orig })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return Start(ctx, Options{Enabled: true, CurrentVersion: "1.0.0", Interval: time.Hour, ReleasesAPIURL: apiURL})
}

func TestController_FailedLookupIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := startController(t, srv.URL)
	s := waitStatus(t, c, isState(proto.UpdateStateFailed))

	if !strings.Contains(s.LastError, "unexpected status 500") {
		t.Errorf("LastError = %q, want it to mention status 500", s.LastError)
	}
	if _, err := time.Parse(time.RFC3339, s.LastCheckedAt); err != nil {
		t.Errorf("LastCheckedAt = %q, want RFC 3339: %v", s.LastCheckedAt, err)
	}
	if s.LatestVersion != "" {
		t.Errorf("LatestVersion = %q, want empty when no release was ever fetched", s.LatestVersion)
	}
}

func TestController_UpToDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.0.0","assets":[]}`))
	}))
	defer srv.Close()

	c := startController(t, srv.URL)
	s := waitStatus(t, c, isState(proto.UpdateStateUpToDate))

	if s.LatestVersion != "1.0.0" || s.LastError != "" || s.LastCheckedAt == "" {
		t.Errorf("status = %+v, want latest 1.0.0, no error, last_checked_at set", s)
	}
}

// TestController_PendingThenFailedAndSingleFlight blocks the archive download
// so the pending state and the single-flight rule can be observed.
func TestController_PendingThenFailedAndSingleFlight(t *testing.T) {
	if _, err := archiveAssetName(runtime.GOOS, runtime.GOARCH); err != nil {
		t.Skipf("unsupported platform: %v", err)
	}
	archiveName, _ := archiveAssetName(runtime.GOOS, runtime.GOARCH)

	var latestHits atomic.Int32
	gate := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		latestHits.Add(1)
		w.Write([]byte(`{"tag_name":"v9.9.9","assets":[` +
			`{"name":"` + archiveName + `","browser_download_url":"http://` + r.Host + `/archive"},` +
			`{"name":"command-relay-agent_9.9.9_checksums.txt","browser_download_url":"http://` + r.Host + `/checksums"}` +
			`]}`))
	})
	mux.HandleFunc("/archive", func(w http.ResponseWriter, r *http.Request) {
		<-gate
		w.WriteHeader(http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := startController(t, srv.URL+"/latest")

	pending := waitStatus(t, c, isState(proto.UpdateStatePending))
	if pending.LatestVersion != "9.9.9" || pending.LastError != "" || pending.LastCheckedAt == "" {
		t.Errorf("pending status = %+v, want latest 9.9.9, no error, last_checked_at set", pending)
	}

	started, err := c.Trigger()
	if err != nil || started {
		t.Fatalf("Trigger during a running check = (%v, %v), want (false, nil)", started, err)
	}
	if got := latestHits.Load(); got != 1 {
		t.Fatalf("release lookups = %d, want 1 (no second check while one runs)", got)
	}

	close(gate)
	failed := waitStatus(t, c, isState(proto.UpdateStateFailed))
	if failed.LatestVersion != "9.9.9" {
		t.Errorf("LatestVersion after failure = %q, want 9.9.9", failed.LatestVersion)
	}
	if !strings.Contains(failed.LastError, archiveName) || !strings.Contains(failed.LastError, "unexpected status 500") {
		t.Errorf("LastError = %q, want it to name %s and status 500", failed.LastError, archiveName)
	}

	// Idle again: a trigger starts a new check without waiting for the interval.
	started, err = c.Trigger()
	if err != nil || !started {
		t.Fatalf("Trigger when idle = (%v, %v), want (true, nil)", started, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for latestHits.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("release lookups = %d, want a second check after Trigger", latestHits.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestController_RecoveryClearsError(t *testing.T) {
	var healthy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"tag_name":"v1.0.0","assets":[]}`))
	}))
	defer srv.Close()

	c := startController(t, srv.URL)
	waitStatus(t, c, isState(proto.UpdateStateFailed))

	healthy.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for {
		// The initial check may still be releasing its claim; retry until a trigger is accepted.
		started, err := c.Trigger()
		if err != nil {
			t.Fatalf("Trigger: %v", err)
		}
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Trigger was never accepted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s := waitStatus(t, c, isState(proto.UpdateStateUpToDate))
	if s.LastError != "" || s.LatestVersion != "1.0.0" {
		t.Errorf("status after recovery = %+v, want no error and latest 1.0.0", s)
	}
}

func TestController_ChangesIsSignaled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.0.0","assets":[]}`))
	}))
	defer srv.Close()

	c := startController(t, srv.URL)
	select {
	case <-c.Changes():
	case <-time.After(5 * time.Second):
		t.Fatal("no change signaled after the first check")
	}
	if got := c.Status().State; got != proto.UpdateStateUpToDate {
		t.Errorf("state after the first signal = %q, want up_to_date", got)
	}
}

func TestController_DisabledNeverChecksAndRejectsTrigger(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("HTTP request made by a disabled controller")
	}))
	defer srv.Close()

	tests := []struct {
		name    string
		opts    Options
		wantErr string
	}{
		{"setting off", Options{Enabled: false, CurrentVersion: "1.0.0"}, "auto-update is disabled: AUTO_UPDATE_ENABLED is false"},
		{"explicit reason", Options{Enabled: false, CurrentVersion: "1.0.0", DisabledReason: "not running as a Windows service"}, "auto-update is disabled: not running as a Windows service"},
		{"development build", Options{Enabled: true, CurrentVersion: "dev"}, "auto-update is disabled: development build"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.Interval = time.Millisecond
			tt.opts.ReleasesAPIURL = srv.URL
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			c := Start(ctx, tt.opts)
			if got := c.Status(); got != (proto.UpdateStatus{State: proto.UpdateStateDisabled}) {
				t.Errorf("Status() = %+v, want only state disabled", got)
			}
			started, err := c.Trigger()
			if started || err == nil || err.Error() != tt.wantErr {
				t.Errorf("Trigger() = (%v, %v), want (false, %q)", started, err, tt.wantErr)
			}
			if !errors.Is(err, ErrDisabled) {
				t.Errorf("Trigger error %v does not wrap ErrDisabled", err)
			}
			if got, want := c.DisabledReason(), strings.TrimPrefix(tt.wantErr, "auto-update is disabled: "); got != want {
				t.Errorf("DisabledReason() = %q, want %q", got, want)
			}
			time.Sleep(20 * time.Millisecond)
		})
	}
}

func TestController_EnabledHasNoDisabledReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := startController(t, srv.URL)
	if got := c.DisabledReason(); got != "" {
		t.Errorf("DisabledReason() = %q, want empty for an enabled controller", got)
	}
}
