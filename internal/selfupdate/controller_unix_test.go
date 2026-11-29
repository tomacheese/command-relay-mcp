//go:build !windows

package selfupdate

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// TestController_NoFurtherCheckAfterInstall: once an update is installed the
// process is about to be replaced, so neither a trigger nor a tick may start
// another check, and the state stays pending.
func TestController_NoFurtherCheckAfterInstall(t *testing.T) {
	archiveName, err := archiveAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported platform: %v", err)
	}
	archiveData := buildTarGz(t, map[string][]byte{binaryName: []byte("new binary contents")})
	checksumsData := checksumsFileFor(t, archiveData, archiveName)

	var latestHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		latestHits.Add(1)
		w.Write([]byte(`{"tag_name":"v9.9.9","assets":[` +
			`{"name":"` + archiveName + `","browser_download_url":"http://` + r.Host + `/archive"},` +
			`{"name":"command-relay-agent_9.9.9_checksums.txt","browser_download_url":"http://` + r.Host + `/checksums"}` +
			`]}`))
	})
	mux.HandleFunc("/archive", func(w http.ResponseWriter, r *http.Request) { w.Write(archiveData) })
	mux.HandleFunc("/checksums", func(w http.ResponseWriter, r *http.Request) { w.Write(checksumsData) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var execCalls atomic.Int32
	origExec := execSelf
	execSelf = func(argv0 string, argv, envv []string) error { execCalls.Add(1); return nil }
	defer func() { execSelf = origExec }()

	c := startController(t, srv.URL+"/latest")
	deadline := time.Now().Add(5 * time.Second)
	for execCalls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the update was never installed")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Give the loop time to (wrongly) release its claim, then try to start another check.
	time.Sleep(50 * time.Millisecond)
	started, err := c.Trigger()
	if err != nil || started {
		t.Fatalf("Trigger after an install = (%v, %v), want (false, nil)", started, err)
	}
	if got := latestHits.Load(); got != 1 {
		t.Fatalf("release lookups = %d, want 1", got)
	}
	if got := c.Status().State; got != proto.UpdateStatePending {
		t.Fatalf("state after an install = %q, want pending", got)
	}
}
