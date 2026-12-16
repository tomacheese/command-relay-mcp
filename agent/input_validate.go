package agent

import "command-relay-mcp/internal/proto"

// The Gateway rejects bad window and input arguments before any device call
// with the same rules the Agent applies, so these wrap the normalizers
// instead of restating them.

func ValidateWindowListParams(p proto.WindowListParams) *proto.RPCError {
	_, err := normalizeWindowListParams(p)
	return err
}

func ValidateWindowFocusParams(p proto.WindowFocusParams) *proto.RPCError {
	_, err := normalizeWindowFocusParams(p)
	return err
}

func ValidateKeyboardSendParams(p proto.KeyboardSendParams) *proto.RPCError {
	_, err := normalizeKeyboardParams(p)
	return err
}

func ValidateMouseClickParams(p proto.MouseClickParams) *proto.RPCError {
	_, err := normalizeMouseParams(p)
	return err
}
