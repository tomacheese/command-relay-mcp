package proto

import (
	"encoding/json"
	"testing"
)

func TestNetworkMethodsAreNotMutating(t *testing.T) {
	for _, m := range []string{MethodNetworkDNSLookup, MethodNetworkTCPProbe, MethodNetworkHTTPProbe, MethodNetworkListeningPorts} {
		if IsMutatingMethod(m) {
			t.Errorf("%s must not be a mutating method", m)
		}
	}
}

func TestHTTPProbeResultKeepsZeroTTFBAndStatusOmitsMissing(t *testing.T) {
	zero := int64(0)
	data, err := json.Marshal(HTTPProbeResult{URL: "http://x", TTFBMS: &zero})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if got, want := string(data), `{"url":"http://x","ok":false,"ttfb_ms":0,"duration_ms":0}`; got != want {
		t.Fatalf("result = %s, want %s", got, want)
	}
}
