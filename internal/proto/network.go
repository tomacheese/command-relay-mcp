package proto

// Probe error kinds reported in ProbeError.Kind.
const (
	ProbeErrTimeout     = "timeout"
	ProbeErrNotFound    = "not_found"
	ProbeErrRefused     = "refused"
	ProbeErrUnreachable = "unreachable"
	ProbeErrTLS         = "tls"
	ProbeErrOther       = "other"
)

// ProbeError describes a probe that ran and failed. A failed probe is data
// in the result, not an RPC error.
type ProbeError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// DNSLookupResult is the result of network.dns_lookup. Addresses is never
// null.
type DNSLookupResult struct {
	Name       string      `json:"name"`
	OK         bool        `json:"ok"`
	Addresses  []string    `json:"addresses"`
	DurationMS int64       `json:"duration_ms"`
	Error      *ProbeError `json:"error,omitempty"`
}

// TCPProbeResult is the result of network.tcp_probe. DurationMS includes
// name resolution.
type TCPProbeResult struct {
	Host          string      `json:"host"`
	Port          int64       `json:"port"`
	OK            bool        `json:"ok"`
	RemoteAddress string      `json:"remote_address,omitempty"`
	DurationMS    int64       `json:"duration_ms"`
	Error         *ProbeError `json:"error,omitempty"`
}

// HTTPProbeResult is the result of network.http_probe. OK means a response
// was received, whatever its status. The response body is never returned.
type HTTPProbeResult struct {
	URL            string      `json:"url"`
	OK             bool        `json:"ok"`
	StatusCode     *int        `json:"status_code,omitempty"`
	Proto          string      `json:"proto,omitempty"`
	TTFBMS         *int64      `json:"ttfb_ms,omitempty"`
	DurationMS     int64       `json:"duration_ms"`
	RedirectTarget string      `json:"redirect_target,omitempty"`
	BodyTruncated  bool        `json:"body_truncated,omitempty"`
	Error          *ProbeError `json:"error,omitempty"`
}

// ListeningPort is one listening TCP socket or one unconnected UDP socket.
// Protocol is "tcp" or "udp"; the address family shows in LocalAddress.
// PID and Process are omitted when the OS does not expose the owner.
type ListeningPort struct {
	Protocol     string `json:"protocol"`
	LocalAddress string `json:"local_address"`
	Port         int    `json:"port"`
	PID          *int   `json:"pid,omitempty"`
	Process      string `json:"process,omitempty"`
}

// ListeningPortsResult is the result of network.listening_ports. Ports is
// never null.
type ListeningPortsResult struct {
	Ports                 []ListeningPort `json:"ports"`
	Truncated             bool            `json:"truncated"`
	ProcessInfoIncomplete bool            `json:"process_info_incomplete,omitempty"`
}
