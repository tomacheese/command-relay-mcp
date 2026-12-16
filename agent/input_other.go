//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"runtime"
)

func platformRunInput(context.Context, string, any) (json.RawMessage, error) {
	return nil, unsupportedInput(runtime.GOOS)
}
