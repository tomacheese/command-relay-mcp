package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	httpDefaultTimeoutMS = 10000
	httpMaxURLBytes      = 2048
	httpBodyDrainCap     = 1 << 20
	httpProbeUserAgent   = "command-relay-probe"
)

type HTTPProbeParams struct {
	URL       string `json:"url"`
	TimeoutMS *int64 `json:"timeout_ms,omitempty"`
}

func validateProbeURL(raw string) (*url.URL, *proto.RPCError) {
	if raw == "" || len(raw) > httpMaxURLBytes {
		return nil, invalidRequest("url must be 1 to %d bytes, got %d", httpMaxURLBytes, len(raw))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, invalidRequest("url is not valid: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, invalidRequest("url scheme must be http or https, got %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, invalidRequest("url must have a host")
	}
	if u.User != nil {
		return nil, invalidRequest("url must not contain credentials")
	}
	return u, nil
}

// HTTPProbe implements network.http_probe: one GET with fixed headers, no
// redirect following and no proxy. The body is discarded, never returned.
func (h *NetworkHandlers) HTTPProbe(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p HTTPProbeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidRequest("%v", err)
	}
	target, rpcErr := validateProbeURL(p.URL)
	if rpcErr != nil {
		return nil, rpcErr
	}
	timeout, rpcErr := probeTimeout(p.TimeoutMS, httpDefaultTimeoutMS)
	if rpcErr != nil {
		return nil, rpcErr
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, invalidRequest("url is not valid: %v", err)
	}
	req.Header.Set("User-Agent", httpProbeUserAgent)
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	start := time.Now()
	result := proto.HTTPProbeResult{URL: p.URL}
	resp, err := client.Do(req)
	if err != nil {
		result.DurationMS = time.Since(start).Milliseconds()
		result.Error = probeFailure(ctx, probeCtx, err)
		return result, nil
	}
	defer resp.Body.Close()

	ttfb := time.Since(start).Milliseconds()
	status := resp.StatusCode
	result.OK, result.StatusCode, result.Proto, result.TTFBMS = true, &status, resp.Proto, &ttfb
	if status >= 300 && status < 400 {
		if loc, err := resp.Location(); err == nil {
			result.RedirectTarget = loc.String()
		}
	}
	// A read error or the deadline here leaves the body partly unread; the
	// response itself was received, so the probe stays ok.
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, httpBodyDrainCap+1))
	result.BodyTruncated = err != nil || n > httpBodyDrainCap
	result.DurationMS = time.Since(start).Milliseconds()
	return result, nil
}
