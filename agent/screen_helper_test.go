package agent

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestScreenHelperArgsRoundTrip(t *testing.T) {
	p := screenParams{Monitor: "2", MaxWidth: 1280, Format: "png"}
	got, stage, err := parseScreenHelperArgs(screenHelperArgs(p, screenStageSystem))
	if err != nil || got != p || stage != "system" {
		t.Fatalf("got %+v %q %v, want %+v system", got, stage, err, p)
	}
	jp := screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80}
	got, stage, err = parseScreenHelperArgs(screenHelperArgs(jp, screenStageUser))
	if err != nil || got != jp || stage != "user" {
		t.Fatalf("got %+v %q %v, want %+v user", got, stage, err, jp)
	}
}

func TestParseScreenHelperArgsRejects(t *testing.T) {
	good := screenHelperArgs(screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80}, screenStageUser)
	cases := map[string][]string{
		"too short":  good[:5],
		"wrong arg":  append([]string{"--other"}, good[1:]...),
		"bad stage":  screenHelperArgs(screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80}, "root"),
		"bad width":  screenHelperArgs(screenParams{Monitor: "primary", MaxWidth: 5, Format: "jpeg", Quality: 80}, screenStageUser),
		"bad format": screenHelperArgs(screenParams{Monitor: "primary", MaxWidth: 1920, Format: "tiff", Quality: 80}, screenStageUser),
	}
	for name, args := range cases {
		if _, _, err := parseScreenHelperArgs(args); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestDecodeScreenHelperOutput(t *testing.T) {
	want := proto.ScreenCaptureResult{Format: "jpeg", Desktop: "default", Width: 4, Data: []byte("x")}
	raw, _ := json.Marshal(screenHelperEnvelope{Result: &want})
	got, err := decodeScreenHelperOutput(raw)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
}

func TestDecodeScreenHelperOutputErrors(t *testing.T) {
	cases := []struct {
		name string
		out  string
		code string
		msg  string
		sent error
	}{
		{"secure", `{"error":{"kind":"secure_desktop_active","message":"denied"}}`, "", "", errSecureDesktopActive},
		{"invalid", `{"error":{"kind":"invalid_request","message":"monitor 4 does not exist"}}`, proto.ErrInvalidRequest, "monitor 4 does not exist", nil},
		{"too large", `{"error":{"kind":"screenshot_too_large","message":"big"}}`, proto.ErrScreenshotTooLarge, "big", nil},
		{"failed", `{"error":{"kind":"capture_failed","message":"BitBlt: Access is denied."}}`, proto.ErrCaptureFailed, "BitBlt: Access is denied.", nil},
		{"unknown kind", `{"error":{"kind":"weird","message":"m"}}`, proto.ErrCaptureFailed, `the capture helper reported unknown error kind "weird": m`, nil},
		{"empty", ``, proto.ErrCaptureFailed, "the capture helper wrote output that is not valid JSON: unexpected end of JSON input", nil},
		{"neither", `{}`, proto.ErrCaptureFailed, "the capture helper output has neither or both of result and error", nil},
	}
	for _, c := range cases {
		_, err := decodeScreenHelperOutput([]byte(c.out))
		if c.sent != nil {
			if !errors.Is(err, c.sent) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.sent)
			}
			continue
		}
		var rpc *proto.RPCError
		if !errors.As(err, &rpc) || rpc.Code != c.code || rpc.Message != c.msg {
			t.Errorf("%s: err = %v, want %s %q", c.name, err, c.code, c.msg)
		}
	}
}

func TestScreenHelperErrorFor(t *testing.T) {
	cases := []struct {
		err  error
		want screenHelperError
	}{
		{errSecureDesktopActive, screenHelperError{screenKindSecureDesktopActive, "the secure desktop is active"}},
		{&proto.RPCError{Code: proto.ErrInvalidRequest, Message: "m"}, screenHelperError{screenKindInvalidRequest, "m"}},
		{&proto.RPCError{Code: proto.ErrScreenshotTooLarge, Message: "m"}, screenHelperError{screenKindTooLarge, "m"}},
		{&proto.RPCError{Code: proto.ErrInternal, Message: "m"}, screenHelperError{screenKindCaptureFailed, "m"}},
		{errors.New("boom"), screenHelperError{screenKindCaptureFailed, "boom"}},
	}
	for _, c := range cases {
		if got := screenHelperErrorFor(c.err); got != c.want {
			t.Errorf("%v: got %+v, want %+v", c.err, got, c.want)
		}
	}
}
