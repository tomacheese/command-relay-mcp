package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type FileSearchToolParams struct {
	DeviceID    string `json:"device_id"`
	Root        string `json:"root"`
	NamePattern string `json:"name_pattern"`
	MaxResults  *int64 `json:"max_results,omitempty"`
}

type ContentGrepToolParams struct {
	DeviceID        string `json:"device_id"`
	Root            string `json:"root"`
	Pattern         string `json:"pattern"`
	Glob            string `json:"glob,omitempty"`
	Backend         string `json:"backend,omitempty"`
	MaxMatches      *int64 `json:"max_matches,omitempty"`
	MaxBytesScanned *int64 `json:"max_bytes_scanned,omitempty"`
}

const fileSearchDescription = "Find regular files by base-name glob (path.Match syntax: * ? [...], case-sensitive) under one root directory. " +
	"Returns absolute path, size and mod_time for up to max_results files (1 to 1000, default 100). " +
	"Hidden files and files that a .gitignore would exclude are included; symlinks are not followed or listed. " +
	"truncated is true, with truncated_by max_results, entries_visited (walk limit of 200000 entries) or timeout (20 seconds), when more could exist. " +
	"Unreadable directories are skipped. An Agent that predates this tool answers invalid_request: unknown method: file.search."

const contentGrepDescription = "Search file contents under one root directory and return path, 1-based line number and the matching line (cut to 512 bytes, text_truncated says so). " +
	"pattern is a regular expression in the syntax common to Go RE2 and Rust regex (1 to 1024 bytes), matched per line. " +
	"glob optionally restricts the base names searched and supports only * ? [...] literals (/ \\ { } ! are rejected). " +
	"max_matches is 1 to 1000 (default 100) and max_bytes_scanned is 1 to 1073741824 (default 64 MiB). " +
	"Binary files, unreadable files and symlinks are skipped. truncated_by is max_matches, max_bytes_scanned, entries_visited or timeout (20 seconds). " +
	"backend is auto (default: ripgrep when the Agent finds rg on its PATH, otherwise the builtin matcher), ripgrep (unsupported when unavailable, never falls back) or builtin; the result's backend names the one that ran. " +
	"Backend differences: builtin searches hidden and ignored files and enforces max_bytes_scanned exactly; ripgrep honors .ignore/.gitignore (inside a git work tree) and skips hidden files, treats glob as an override that also includes ignored and hidden files, and checks max_bytes_scanned only after matching files, so its hard bound is the 20-second timeout. " +
	"An Agent that predates this tool answers invalid_request: unknown method: content.grep."

func registerSearchTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "file_search", Description: fileSearchDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in FileSearchToolParams) (*mcp.CallToolResult, agent.FileSearchResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileSearch, agent.FileSearchParams{Root: in.Root, NamePattern: in.NamePattern, MaxResults: in.MaxResults})
			if err != nil {
				return nil, agent.FileSearchResult{}, err
			}
			var out agent.FileSearchResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.FileSearchResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "content_grep", Description: contentGrepDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in ContentGrepToolParams) (*mcp.CallToolResult, agent.ContentGrepResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodContentGrep, agent.ContentGrepParams{
				Root: in.Root, Pattern: in.Pattern, Glob: in.Glob, Backend: in.Backend,
				MaxMatches: in.MaxMatches, MaxBytesScanned: in.MaxBytesScanned,
			})
			if err != nil {
				return nil, agent.ContentGrepResult{}, err
			}
			var out agent.ContentGrepResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ContentGrepResult{}, err
			}
			return nil, out, nil
		})
}
