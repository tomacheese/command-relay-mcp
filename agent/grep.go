package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"command-relay-mcp/internal/proto"
)

const (
	grepDefaultMatches = 100
	grepMaxMatches     = 1000
	grepDefaultBytes   = 64 << 20
	grepMaxBytes       = 1 << 30
	grepMaxPattern     = 1024
)

const grepBackendAuto = "auto"

type ContentGrepParams struct {
	Root            string `json:"root"`
	Pattern         string `json:"pattern"`
	Glob            string `json:"glob,omitempty"`
	Backend         string `json:"backend,omitempty"`
	MaxMatches      *int64 `json:"max_matches,omitempty"`
	MaxBytesScanned *int64 `json:"max_bytes_scanned,omitempty"`
}

// Grep implements content.grep.
func (h *FileHandlers) Grep(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p ContentGrepParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	if len(p.Pattern) < 1 || len(p.Pattern) > grepMaxPattern {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("pattern must be 1 to %d bytes, got %d", grepMaxPattern, len(p.Pattern))}
	}
	re, err := regexp.Compile(p.Pattern)
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("pattern %q is not a valid regular expression: %v", p.Pattern, err)}
	}
	if p.Glob != "" {
		if rpcErr := validateGlob(p.Glob, "glob", true); rpcErr != nil {
			return nil, rpcErr
		}
	}
	switch p.Backend {
	case "", grepBackendAuto, backendRipgrep, backendBuiltin:
	default:
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf(`backend %q must be "auto", "ripgrep" or "builtin"`, p.Backend)}
	}
	maxMatches, rpcErr := optionalLimit(p.MaxMatches, "max_matches", grepDefaultMatches, 1, grepMaxMatches)
	if rpcErr != nil {
		return nil, rpcErr
	}
	maxBytes, rpcErr := optionalLimit(p.MaxBytesScanned, "max_bytes_scanned", grepDefaultBytes, 1, grepMaxBytes)
	if rpcErr != nil {
		return nil, rpcErr
	}
	root, rpcErr := resolveSearchRoot(p.Root)
	if rpcErr != nil {
		return nil, rpcErr
	}

	if p.Backend != backendBuiltin {
		rg, lookupErr := ripgrepLookup()
		if lookupErr == nil {
			result, rpcErr, startErr := grepRipgrep(ctx, rg, root, p.Pattern, p.Glob, maxMatches, maxBytes)
			if startErr == nil {
				if rpcErr != nil {
					return nil, rpcErr
				}
				return result, nil
			}
			lookupErr = startErr
		}
		if p.Backend == backendRipgrep {
			return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "ripgrep backend is not available: " + lookupErr.Error()}
		}
	}
	return grepBuiltin(ctx, root, re, p.Glob, maxMatches, maxBytes), nil
}
