package agent

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"reflect"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestNormalizeScreenParams_Defaults(t *testing.T) {
	got, rpcErr := normalizeScreenParams(proto.ScreenCaptureParams{})
	if rpcErr != nil {
		t.Fatalf("unexpected error: %v", rpcErr)
	}
	want := screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNormalizeScreenParams_Valid(t *testing.T) {
	cases := []struct {
		name string
		in   proto.ScreenCaptureParams
		want screenParams
	}{
		{"min width", proto.ScreenCaptureParams{MaxWidth: 160}, screenParams{"primary", 160, "jpeg", 80}},
		{"max width", proto.ScreenCaptureParams{MaxWidth: 7680}, screenParams{"primary", 7680, "jpeg", 80}},
		{"index", proto.ScreenCaptureParams{Monitor: "2"}, screenParams{"2", 1920, "jpeg", 80}},
		{"png", proto.ScreenCaptureParams{Format: "png"}, screenParams{"primary", 1920, "png", 0}},
		{"jpeg quality", proto.ScreenCaptureParams{Format: "jpeg", Quality: 100}, screenParams{"primary", 1920, "jpeg", 100}},
	}
	for _, c := range cases {
		got, rpcErr := normalizeScreenParams(c.in)
		if rpcErr != nil {
			t.Errorf("%s: unexpected error %v", c.name, rpcErr)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestNormalizeScreenParams_Invalid(t *testing.T) {
	cases := []struct {
		name string
		in   proto.ScreenCaptureParams
		msg  string
	}{
		{"width below", proto.ScreenCaptureParams{MaxWidth: 159}, "max_width must be 160 to 7680, got 159"},
		{"width above", proto.ScreenCaptureParams{MaxWidth: 7681}, "max_width must be 160 to 7680, got 7681"},
		{"negative width", proto.ScreenCaptureParams{MaxWidth: -1}, "max_width must be 160 to 7680, got -1"},
		{"format", proto.ScreenCaptureParams{Format: "gif"}, `format must be "jpeg" or "png", got "gif"`},
		{"monitor text", proto.ScreenCaptureParams{Monitor: "left"}, `monitor must be "primary" or a non-negative index, got "left"`},
		{"monitor negative", proto.ScreenCaptureParams{Monitor: "-1"}, `monitor must be "primary" or a non-negative index, got "-1"`},
		{"quality high", proto.ScreenCaptureParams{Quality: 101}, "quality must be 1 to 100, got 101"},
		{"quality negative", proto.ScreenCaptureParams{Quality: -5}, "quality must be 1 to 100, got -5"},
		{"quality with png", proto.ScreenCaptureParams{Format: "png", Quality: 50}, "quality applies to jpeg only, got 50 with png"},
	}
	for _, c := range cases {
		_, rpcErr := normalizeScreenParams(c.in)
		if rpcErr == nil {
			t.Errorf("%s: expected an error", c.name)
			continue
		}
		if rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != c.msg {
			t.Errorf("%s: got %s %q, want invalid_request %q", c.name, rpcErr.Code, rpcErr.Message, c.msg)
		}
	}
}

func TestOrderMonitorsAndSelect(t *testing.T) {
	raw := []proto.ScreenMonitor{
		{Left: 0, Top: 0, Width: 2560, Height: 1440, Primary: true},
		{Left: 2560, Top: 0, Width: 1920, Height: 1080},
		{Left: -1920, Top: 0, Width: 1920, Height: 1080},
	}
	got := orderMonitors(raw)
	wantLefts := []int{-1920, 0, 2560}
	for i, m := range got {
		if m.Left != wantLefts[i] || m.Index != i {
			t.Fatalf("monitor %d = %+v, want left %d index %d", i, m, wantLefts[i], i)
		}
	}
	if raw[0].Index != 0 || raw[2].Left != -1920 {
		t.Fatalf("input was modified: %+v", raw)
	}

	primary, rpcErr := selectMonitor(got, "primary")
	if rpcErr != nil || primary.Left != 0 || primary.Index != 1 || !primary.Primary {
		t.Fatalf("primary = %+v, %v", primary, rpcErr)
	}
	second, rpcErr := selectMonitor(got, "2")
	if rpcErr != nil || second.Left != 2560 {
		t.Fatalf("index 2 = %+v, %v", second, rpcErr)
	}
	_, rpcErr = selectMonitor(got, "3")
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "monitor 3 does not exist: the device has 3 monitors (0 to 2)" {
		t.Fatalf("out of range = %v", rpcErr)
	}
}

func TestSelectMonitor_SingleMonitorMessage(t *testing.T) {
	_, rpcErr := selectMonitor([]proto.ScreenMonitor{{Index: 0, Primary: true, Width: 10, Height: 10}}, "1")
	if rpcErr == nil || rpcErr.Message != "monitor 1 does not exist: the device has 1 monitor (index 0)" {
		t.Fatalf("got %v", rpcErr)
	}
}

func TestSelectMonitor_NoPrimary(t *testing.T) {
	_, rpcErr := selectMonitor([]proto.ScreenMonitor{{Index: 0, Width: 10, Height: 10}}, "primary")
	if rpcErr == nil || rpcErr.Code != proto.ErrCaptureFailed {
		t.Fatalf("got %v, want capture_failed", rpcErr)
	}
}

func checkerboard(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{A: 255}
			if (x+y)%2 == 0 {
				c = color.RGBA{255, 255, 255, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestDownscale_AreaAverage(t *testing.T) {
	out := downscale(checkerboard(4, 2), 2)
	if b := out.Bounds(); b.Dx() != 2 || b.Dy() != 1 {
		t.Fatalf("size = %v, want 2x1", b)
	}
	want := color.RGBA{128, 128, 128, 255}
	for x := 0; x < 2; x++ {
		if got := out.RGBAAt(x, 0); got != want {
			t.Errorf("pixel %d = %v, want %v", x, got, want)
		}
	}
}

func TestDownscale_NeverUpscales(t *testing.T) {
	src := checkerboard(100, 50)
	out := downscale(src, 1920)
	if b := out.Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Fatalf("size = %v, want 100x50", b)
	}
	if !reflect.DeepEqual(out.Pix, src.Pix) {
		t.Fatal("pixels changed without scaling")
	}
}

func TestDownscale_KeepsAspect(t *testing.T) {
	out := downscale(image.NewRGBA(image.Rect(0, 0, 2560, 1440)), 1920)
	if b := out.Bounds(); b.Dx() != 1920 || b.Dy() != 1080 {
		t.Fatalf("size = %v, want 1920x1080", b)
	}
	thin := downscale(image.NewRGBA(image.Rect(0, 0, 3000, 1)), 300)
	if b := thin.Bounds(); b.Dx() != 300 || b.Dy() != 1 {
		t.Fatalf("thin size = %v, want 300x1", b)
	}
}

func TestEncodeScreen_RoundTrip(t *testing.T) {
	src := checkerboard(64, 32)
	for _, format := range []string{"jpeg", "png"} {
		data, err := encodeScreen(src, format, 80)
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		var cfg image.Config
		if format == "jpeg" {
			cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
		} else {
			cfg, err = png.DecodeConfig(bytes.NewReader(data))
		}
		if err != nil || cfg.Width != 64 || cfg.Height != 32 {
			t.Errorf("%s: config = %+v err = %v", format, cfg, err)
		}
	}
}

func TestEncodeScreen_TooLarge(t *testing.T) {
	old := screenMaxBytes
	screenMaxBytes = 10
	defer func() { screenMaxBytes = old }()
	_, err := encodeScreen(checkerboard(64, 32), "png", 0)
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Code != proto.ErrScreenshotTooLarge {
		t.Fatalf("err = %v, want screenshot_too_large", err)
	}
}

func TestScreenMimeType(t *testing.T) {
	if screenMimeType("jpeg") != "image/jpeg" || screenMimeType("png") != "image/png" {
		t.Fatal("unexpected MIME types")
	}
}
