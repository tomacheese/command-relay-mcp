package agent

import (
	"context"
	"encoding/json"
	"time"

	"command-relay-mcp/internal/proto"
)

const dnsDefaultTimeoutMS = 5000

type DNSLookupParams struct {
	Name      string `json:"name"`
	TimeoutMS *int64 `json:"timeout_ms,omitempty"`
}

// DNSLookup implements network.dns_lookup with the resolver configuration of
// the Agent's host.
func (h *NetworkHandlers) DNSLookup(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p DNSLookupParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidRequest("%v", err)
	}
	if rpcErr := validateProbeHost("name", p.Name); rpcErr != nil {
		return nil, rpcErr
	}
	timeout, rpcErr := probeTimeout(p.TimeoutMS, dnsDefaultTimeoutMS)
	if rpcErr != nil {
		return nil, rpcErr
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	addrs, err := lookupIPAddr(probeCtx, p.Name)
	result := proto.DNSLookupResult{Name: p.Name, Addresses: []string{}, DurationMS: time.Since(start).Milliseconds()}
	if err != nil {
		result.Error = probeFailure(ctx, probeCtx, err)
		return result, nil
	}
	seen := map[string]bool{}
	for _, a := range addrs {
		s := a.String()
		if !seen[s] {
			seen[s] = true
			result.Addresses = append(result.Addresses, s)
		}
	}
	result.OK = true
	return result, nil
}
