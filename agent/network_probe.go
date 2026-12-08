package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	probeMinTimeoutMS = 1
	probeMaxTimeoutMS = 30000
	probeMaxHostBytes = 253
)

// NetworkHandlers implements the network.* read-only diagnostics.
type NetworkHandlers struct{}

func NewNetworkHandlers() *NetworkHandlers { return &NetworkHandlers{} }

// Seams so tests do not depend on the machine's resolver or routing.
var (
	lookupIPAddr = net.DefaultResolver.LookupIPAddr
	dialContext  = (&net.Dialer{}).DialContext
)

func invalidRequest(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

// validateProbeHost accepts a host name or IP literal. Whitespace, control
// characters and "/" are rejected so a URL or a command cannot be passed in.
func validateProbeHost(field, value string) *proto.RPCError {
	if value == "" || len(value) > probeMaxHostBytes {
		return invalidRequest("%s must be 1 to %d bytes, got %d", field, probeMaxHostBytes, len(value))
	}
	for _, r := range value {
		if r <= ' ' || r == 0x7f || r == '/' {
			return invalidRequest("%s contains a forbidden character %q", field, r)
		}
	}
	return nil
}

// probeTimeout resolves the optional timeout_ms argument.
func probeTimeout(v *int64, defaultMS int64) (time.Duration, *proto.RPCError) {
	ms, rpcErr := optionalLimit(v, "timeout_ms", defaultMS, probeMinTimeoutMS, probeMaxTimeoutMS)
	if rpcErr != nil {
		return 0, rpcErr
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// probeFailure turns a probe error into result data. Only the probe's own
// deadline counts as a timeout: a cancelled caller context is reported as other.
func probeFailure(parent, probe context.Context, err error) *proto.ProbeError {
	return &proto.ProbeError{Kind: probeErrorKind(parent, probe, err), Message: clampProbeMessage(err.Error())}
}

func probeErrorKind(parent, probe context.Context, err error) string {
	if parent.Err() != nil {
		return proto.ProbeErrOther
	}
	if errors.Is(probe.Err(), context.DeadlineExceeded) {
		return proto.ProbeErrTimeout
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		switch {
		case dnsErr.IsNotFound:
			return proto.ProbeErrNotFound
		case dnsErr.IsTimeout:
			return proto.ProbeErrTimeout
		}
	}
	var (
		certErr   *tls.CertificateVerificationError
		headerErr tls.RecordHeaderError
		alertErr  tls.AlertError
	)
	switch {
	case errors.As(err, &certErr), errors.As(err, &headerErr), errors.As(err, &alertErr):
		return proto.ProbeErrTLS
	case isConnRefused(err):
		return proto.ProbeErrRefused
	case isUnreachable(err):
		return proto.ProbeErrUnreachable
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return proto.ProbeErrTimeout
	}
	return proto.ProbeErrOther
}

// clampProbeMessage reuses clampText, whose 512-byte cap is the probe message cap.
func clampProbeMessage(msg string) string {
	text, _ := clampText([]byte(msg))
	return text
}
