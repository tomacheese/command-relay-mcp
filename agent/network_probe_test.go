package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

type probeFunc func(context.Context, json.RawMessage) (any, *proto.RPCError)

func runProbe[T any](t *testing.T, fn probeFunc, params any) T {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	res, rpcErr := fn(context.Background(), raw)
	if rpcErr != nil {
		t.Fatalf("unexpected RPC error: %+v", rpcErr)
	}
	return res.(T)
}

func assertInvalid(t *testing.T, fn probeFunc, params any, wantMsg string) {
	t.Helper()
	raw, _ := json.Marshal(params)
	_, rpcErr := fn(context.Background(), raw)
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != wantMsg {
		t.Fatalf("params %v: got %+v, want invalid_request %q", params, rpcErr, wantMsg)
	}
}

func stubLookup(t *testing.T, fn func(context.Context, string) ([]net.IPAddr, error)) {
	t.Helper()
	old := lookupIPAddr
	lookupIPAddr = fn
	t.Cleanup(func() { lookupIPAddr = old })
}

func stubDial(t *testing.T, fn func(context.Context, string, string) (net.Conn, error)) {
	t.Helper()
	old := dialContext
	dialContext = fn
	t.Cleanup(func() { dialContext = old })
}

func int64p(v int64) *int64 { return &v }

func TestDNSLookupReturnsDedupedAddressesInOrder(t *testing.T) {
	stubLookup(t, func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}, {IP: net.ParseIP("::1")}, {IP: net.ParseIP("10.0.0.2")}, {IP: net.ParseIP("fe80::1"), Zone: "eth0"}}, nil
	})
	got := runProbe[proto.DNSLookupResult](t, NewNetworkHandlers().DNSLookup, DNSLookupParams{Name: "example.test"})
	if !got.OK || got.Error != nil {
		t.Fatalf("result = %+v", got)
	}
	want := []string{"10.0.0.2", "::1", "fe80::1%eth0"}
	if strings.Join(got.Addresses, ",") != strings.Join(want, ",") {
		t.Fatalf("addresses = %v, want %v", got.Addresses, want)
	}
}

func TestDNSLookupIPLiteralResolvesToItself(t *testing.T) {
	got := runProbe[proto.DNSLookupResult](t, NewNetworkHandlers().DNSLookup, DNSLookupParams{Name: "127.0.0.1"})
	if !got.OK || len(got.Addresses) != 1 || got.Addresses[0] != "127.0.0.1" {
		t.Fatalf("result = %+v", got)
	}
}

func TestDNSLookupFailureIsData(t *testing.T) {
	stubLookup(t, func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "nope.invalid", IsNotFound: true}
	})
	got := runProbe[proto.DNSLookupResult](t, NewNetworkHandlers().DNSLookup, DNSLookupParams{Name: "nope.invalid"})
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrNotFound {
		t.Fatalf("result = %+v", got)
	}
	data, _ := json.Marshal(got)
	if !strings.Contains(string(data), `"addresses":[]`) {
		t.Fatalf("addresses must serialize as []: %s", data)
	}
}

func TestDNSLookupResolverDeadlineIsTimeout(t *testing.T) {
	stubLookup(t, func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	start := time.Now()
	got := runProbe[proto.DNSLookupResult](t, NewNetworkHandlers().DNSLookup, DNSLookupParams{Name: "slow.test", TimeoutMS: int64p(50)})
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrTimeout {
		t.Fatalf("result = %+v", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v for a 50ms timeout", elapsed)
	}
}

func TestProbeCancelledCallerIsOtherNotTimeout(t *testing.T) {
	stubLookup(t, func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(DNSLookupParams{Name: "x.test"})
	res, rpcErr := NewNetworkHandlers().DNSLookup(ctx, raw)
	if rpcErr != nil {
		t.Fatalf("rpc error: %+v", rpcErr)
	}
	if got := res.(proto.DNSLookupResult); got.Error == nil || got.Error.Kind != proto.ProbeErrOther {
		t.Fatalf("result = %+v", got)
	}
}

func TestDNSLookupLocalhostWithRealResolver(t *testing.T) {
	got := runProbe[proto.DNSLookupResult](t, NewNetworkHandlers().DNSLookup, DNSLookupParams{Name: "localhost"})
	if !got.OK || len(got.Addresses) == 0 {
		t.Fatalf("result = %+v", got)
	}
}

func TestProbeArgumentValidation(t *testing.T) {
	h := NewNetworkHandlers()
	long := strings.Repeat("a", 254)
	assertInvalid(t, h.DNSLookup, DNSLookupParams{}, "name must be 1 to 253 bytes, got 0")
	assertInvalid(t, h.DNSLookup, DNSLookupParams{Name: long}, "name must be 1 to 253 bytes, got 254")
	assertInvalid(t, h.DNSLookup, DNSLookupParams{Name: "a b"}, `name contains a forbidden character ' '`)
	assertInvalid(t, h.DNSLookup, DNSLookupParams{Name: "http://a"}, `name contains a forbidden character '/'`)
	assertInvalid(t, h.DNSLookup, DNSLookupParams{Name: "a", TimeoutMS: int64p(0)}, "timeout_ms must be between 1 and 30000, got 0")
	assertInvalid(t, h.DNSLookup, DNSLookupParams{Name: "a", TimeoutMS: int64p(30001)}, "timeout_ms must be between 1 and 30000, got 30001")
	assertInvalid(t, h.TCPProbe, TCPProbeParams{Host: "", Port: 80}, "host must be 1 to 253 bytes, got 0")
	assertInvalid(t, h.TCPProbe, TCPProbeParams{Host: "a", Port: 0}, "port must be between 1 and 65535, got 0")
	assertInvalid(t, h.TCPProbe, TCPProbeParams{Host: "a", Port: 65536}, "port must be between 1 and 65535, got 65536")
	assertInvalid(t, h.HTTPProbe, HTTPProbeParams{URL: "file:///etc/passwd"}, `url scheme must be http or https, got "file"`)
	assertInvalid(t, h.HTTPProbe, HTTPProbeParams{URL: "http://user:pw@example.test/"}, "url must not contain credentials")
	assertInvalid(t, h.HTTPProbe, HTTPProbeParams{URL: "http:///path"}, "url must have a host")
	assertInvalid(t, h.HTTPProbe, HTTPProbeParams{URL: ""}, "url must be 1 to 2048 bytes, got 0")
}

func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestTCPProbeConnectsToListener(t *testing.T) {
	l := listenTCP(t)
	addr := l.Addr().(*net.TCPAddr)
	got := runProbe[proto.TCPProbeResult](t, NewNetworkHandlers().TCPProbe, TCPProbeParams{Host: "127.0.0.1", Port: int64(addr.Port)})
	if !got.OK || got.Error != nil || got.RemoteAddress != l.Addr().String() {
		t.Fatalf("result = %+v, want remote %s", got, l.Addr())
	}
}

func TestTCPProbeClosedPortIsRefused(t *testing.T) {
	l := listenTCP(t)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	got := runProbe[proto.TCPProbeResult](t, NewNetworkHandlers().TCPProbe, TCPProbeParams{Host: "127.0.0.1", Port: int64(port)})
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrRefused {
		t.Fatalf("result = %+v", got)
	}
}

func TestTCPProbeUnansweredTargetIsTimeout(t *testing.T) {
	stubDial(t, func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	start := time.Now()
	got := runProbe[proto.TCPProbeResult](t, NewNetworkHandlers().TCPProbe, TCPProbeParams{Host: "blackhole.test", Port: 80, TimeoutMS: int64p(200)})
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrTimeout {
		t.Fatalf("result = %+v", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v for a 200ms timeout", elapsed)
	}
}

func TestTCPProbeUnresolvableHostIsNotFound(t *testing.T) {
	stubDial(t, func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "nope.invalid", IsNotFound: true}}
	})
	got := runProbe[proto.TCPProbeResult](t, NewNetworkHandlers().TCPProbe, TCPProbeParams{Host: "nope.invalid", Port: 80})
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrNotFound {
		t.Fatalf("result = %+v", got)
	}
}

func probeHTTP(t *testing.T, url string, timeoutMS *int64) proto.HTTPProbeResult {
	t.Helper()
	return runProbe[proto.HTTPProbeResult](t, NewNetworkHandlers().HTTPProbe, HTTPProbeParams{URL: url, TimeoutMS: timeoutMS})
}

func TestHTTPProbeReportsStatusAndTimings(t *testing.T) {
	var gotUA atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA.Store(r.UserAgent())
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()
	got := probeHTTP(t, srv.URL, nil)
	if !got.OK || got.Error != nil || got.StatusCode == nil || *got.StatusCode != 200 || got.TTFBMS == nil || got.Proto != "HTTP/1.1" || got.BodyTruncated {
		t.Fatalf("result = %+v", got)
	}
	if ua := gotUA.Load(); ua != "command-relay-probe" {
		t.Fatalf("User-Agent = %v", ua)
	}
	data, _ := json.Marshal(got)
	if strings.Contains(string(data), "hello") {
		t.Fatalf("body leaked into result: %s", data)
	}
}

func TestHTTPProbeDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/target", func(http.ResponseWriter, *http.Request) { targetHits.Add(1) })
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/target", http.StatusFound) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	got := probeHTTP(t, srv.URL+"/start", nil)
	if !got.OK || got.StatusCode == nil || *got.StatusCode != 302 || got.RedirectTarget != srv.URL+"/target" {
		t.Fatalf("result = %+v", got)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target was requested %d times", hits)
	}
}

func TestHTTPProbeServerErrorIsStillOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	got := probeHTTP(t, srv.URL, nil)
	if !got.OK || got.Error != nil || got.StatusCode == nil || *got.StatusCode != 500 {
		t.Fatalf("result = %+v", got)
	}
}

func TestHTTPProbeSlowHeadersIsTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	start := time.Now()
	got := probeHTTP(t, srv.URL, int64p(200))
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrTimeout || got.StatusCode != nil {
		t.Fatalf("result = %+v", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v for a 200ms timeout", elapsed)
	}
}

func TestHTTPProbeDeadlineDuringBodyKeepsResponse(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	got := probeHTTP(t, srv.URL, int64p(200))
	if !got.OK || got.Error != nil || got.StatusCode == nil || *got.StatusCode != 200 || !got.BodyTruncated {
		t.Fatalf("result = %+v", got)
	}
}

func TestHTTPProbeLargeBodyIsTruncatedAndNotReturned(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20+10)))
	}))
	defer srv.Close()
	got := probeHTTP(t, srv.URL, nil)
	if !got.OK || !got.BodyTruncated {
		t.Fatalf("result = %+v", got)
	}
	if data, _ := json.Marshal(got); len(data) > 1024 {
		t.Fatalf("result is %d bytes, body leaked", len(data))
	}
}

func TestHTTPProbeBodyExactlyAtCapIsNotTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20)))
	}))
	defer srv.Close()
	if got := probeHTTP(t, srv.URL, nil); !got.OK || got.BodyTruncated {
		t.Fatalf("result = %+v", got)
	}
}

func TestHTTPProbeUntrustedCertificateIsTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	got := probeHTTP(t, srv.URL, nil)
	if got.OK || got.Error == nil || got.Error.Kind != proto.ProbeErrTLS {
		t.Fatalf("result = %+v", got)
	}
}
