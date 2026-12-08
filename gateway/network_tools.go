package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type DNSLookupToolParams struct {
	DeviceID  string `json:"device_id"`
	Name      string `json:"name"`
	TimeoutMS *int64 `json:"timeout_ms,omitempty"`
}

type TCPProbeToolParams struct {
	DeviceID  string `json:"device_id"`
	Host      string `json:"host"`
	Port      int64  `json:"port"`
	TimeoutMS *int64 `json:"timeout_ms,omitempty"`
}

type HTTPProbeToolParams struct {
	DeviceID  string `json:"device_id"`
	URL       string `json:"url"`
	TimeoutMS *int64 `json:"timeout_ms,omitempty"`
}

const probeCommonDescription = "Read-only and typed: no command is run. The probe runs from the Agent's host with the Agent's permissions and network path, so it can reach any address that host can reach. " +
	"A probe that ran and failed is returned as data (ok false and error with kind timeout, not_found, refused, unreachable, tls or other, plus a message); only invalid arguments are tool errors. " +
	"timeout_ms is 1 to 30000 and is enforced on the Agent for the whole probe; duration_ms is the elapsed time. "

const dnsLookupDescription = "Resolve a host name with the Agent host's resolver configuration and return the addresses in resolver order without duplicates. " +
	"name is a host name or IP literal (1 to 253 bytes, no whitespace or slash); an IP literal resolves to itself. Default timeout_ms is 5000. " +
	probeCommonDescription +
	"An Agent that predates this tool answers invalid_request: unknown method: network.dns_lookup."

const tcpProbeDescription = "Open one TCP connection to host:port and close it at once without sending data. Returns whether it was established, the remote address, and duration_ms, which includes name resolution. " +
	"host is a host name or IP literal; port is 1 to 65535. Default timeout_ms is 3000. " +
	probeCommonDescription +
	"An Agent that predates this tool answers invalid_request: unknown method: network.tcp_probe."

const httpProbeDescription = "Send one GET request to an http or https URL (at most 2048 bytes, no credentials in the URL) and return status_code, proto, ttfb_ms (time to the response headers), duration_ms and, for a 3xx response, redirect_target. " +
	"No custom headers or body can be sent, redirects are not followed, environment proxies are ignored, and TLS certificates are verified (a failure is error kind tls). " +
	"The response body is read and discarded up to 1 MiB for duration_ms and is never returned; body_truncated is true when it was cut short by that cap, a read error or the deadline. " +
	"ok means a response was received, whatever its status. Default timeout_ms is 10000. " +
	probeCommonDescription +
	"An Agent that predates this tool answers invalid_request: unknown method: network.http_probe."

const listeningPortsDescription = "List listening TCP sockets and unconnected UDP sockets with the owning process when the OS exposes it, instead of running ss or netstat. " +
	"Each entry has protocol (tcp or udp), local_address (the family shows in the address), port, and pid and process when known. " +
	"Read-only; the OS socket tables are read directly and no command is run. Sorted by protocol, port and address; truncated is true when more than 2000 entries exist. " +
	"process_info_incomplete is true when some owners may be missing: on Linux an fd directory could not be read (typically another user's process) or the 5-second owner scan ran out of time, and on Windows a process name could not be read. " +
	"On Linux an entry without pid and process belongs to a process the Agent could not see (for example in another PID namespace) or to the kernel, even when the flag is false; on Windows pid is always present and only process can be missing. " +
	"On Linux a socket shared by several processes is attributed to the lowest pid, and process is the kernel's short command name. On Windows process is the executable's base name. " +
	"Implemented for Linux and Windows Agents; other Agents return unsupported. An Agent that predates this tool answers invalid_request: unknown method: network.listening_ports."

func registerNetworkTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "dns_lookup", Description: dnsLookupDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in DNSLookupToolParams) (*mcp.CallToolResult, proto.DNSLookupResult, error) {
			var out proto.DNSLookupResult
			err := networkCall(ctx, reg, in.DeviceID, proto.MethodNetworkDNSLookup, agent.DNSLookupParams{Name: in.Name, TimeoutMS: in.TimeoutMS}, &out)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "tcp_probe", Description: tcpProbeDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in TCPProbeToolParams) (*mcp.CallToolResult, proto.TCPProbeResult, error) {
			var out proto.TCPProbeResult
			err := networkCall(ctx, reg, in.DeviceID, proto.MethodNetworkTCPProbe, agent.TCPProbeParams{Host: in.Host, Port: in.Port, TimeoutMS: in.TimeoutMS}, &out)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "http_probe", Description: httpProbeDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in HTTPProbeToolParams) (*mcp.CallToolResult, proto.HTTPProbeResult, error) {
			var out proto.HTTPProbeResult
			err := networkCall(ctx, reg, in.DeviceID, proto.MethodNetworkHTTPProbe, agent.HTTPProbeParams{URL: in.URL, TimeoutMS: in.TimeoutMS}, &out)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "listening_ports", Description: listeningPortsDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDParams) (*mcp.CallToolResult, proto.ListeningPortsResult, error) {
			var out proto.ListeningPortsResult
			err := networkCall(ctx, reg, in.DeviceID, proto.MethodNetworkListeningPorts, struct{}{}, &out)
			return nil, out, err
		})
}

func networkCall(ctx context.Context, reg *Registry, deviceID, method string, params, out any) error {
	raw, err := deviceCall(ctx, reg, deviceID, method, params)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
