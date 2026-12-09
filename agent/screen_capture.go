package agent

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"sort"
	"strconv"

	"command-relay-mcp/internal/proto"
)

// screenParams is the validated form of proto.ScreenCaptureParams. Quality
// is 0 for png.
type screenParams struct {
	Monitor  string
	MaxWidth int
	Format   string
	Quality  int
}

// screenMaxBytes is a variable only so tests can lower the cap.
var screenMaxBytes = proto.MaxScreenCaptureBytes

func invalidScreenParam(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

// parseMonitorIndex reports whether s is a non-negative decimal index.
func parseMonitorIndex(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 0 && strconv.Itoa(n) == s
}

func normalizeScreenParams(p proto.ScreenCaptureParams) (screenParams, *proto.RPCError) {
	out := screenParams{Monitor: p.Monitor, MaxWidth: p.MaxWidth, Format: p.Format}
	if out.Monitor == "" {
		out.Monitor = "primary"
	}
	if _, ok := parseMonitorIndex(out.Monitor); out.Monitor != "primary" && !ok {
		return out, invalidScreenParam("monitor must be \"primary\" or a non-negative index, got %q", p.Monitor)
	}
	if out.MaxWidth == 0 {
		out.MaxWidth = proto.ScreenCaptureDefaultMaxWidth
	}
	if out.MaxWidth < proto.ScreenCaptureMinMaxWidth || out.MaxWidth > proto.ScreenCaptureMaxMaxWidth {
		return out, invalidScreenParam("max_width must be %d to %d, got %d", proto.ScreenCaptureMinMaxWidth, proto.ScreenCaptureMaxMaxWidth, p.MaxWidth)
	}
	if out.Format == "" {
		out.Format = "jpeg"
	}
	if out.Format != "jpeg" && out.Format != "png" {
		return out, invalidScreenParam("format must be \"jpeg\" or \"png\", got %q", p.Format)
	}
	switch {
	case p.Quality != 0 && out.Format == "png":
		return out, invalidScreenParam("quality applies to jpeg only, got %d with png", p.Quality)
	case out.Format == "jpeg" && p.Quality == 0:
		out.Quality = proto.ScreenCaptureDefaultQuality
	case out.Format == "jpeg" && (p.Quality < 1 || p.Quality > 100):
		return out, invalidScreenParam("quality must be 1 to 100, got %d", p.Quality)
	case out.Format == "jpeg":
		out.Quality = p.Quality
	}
	return out, nil
}

// orderMonitors returns a copy sorted by (left, top) with Index assigned.
// EnumDisplayMonitors order is not guaranteed stable, so the index a caller
// sees must not depend on it.
func orderMonitors(in []proto.ScreenMonitor) []proto.ScreenMonitor {
	out := append([]proto.ScreenMonitor(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Left != out[j].Left {
			return out[i].Left < out[j].Left
		}
		return out[i].Top < out[j].Top
	})
	for i := range out {
		out[i].Index = i
	}
	return out
}

// selectMonitor picks the monitor named by spec ("primary" or an index) from
// monitors that orderMonitors already ordered.
func selectMonitor(monitors []proto.ScreenMonitor, spec string) (proto.ScreenMonitor, *proto.RPCError) {
	if spec == "primary" {
		for _, m := range monitors {
			if m.Primary {
				return m, nil
			}
		}
		return proto.ScreenMonitor{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "no primary monitor reported"}
	}
	idx, ok := parseMonitorIndex(spec)
	if !ok {
		return proto.ScreenMonitor{}, invalidScreenParam("monitor must be \"primary\" or a non-negative index, got %q", spec)
	}
	if idx >= len(monitors) {
		if len(monitors) == 1 {
			return proto.ScreenMonitor{}, invalidScreenParam("monitor %d does not exist: the device has 1 monitor (index 0)", idx)
		}
		return proto.ScreenMonitor{}, invalidScreenParam("monitor %d does not exist: the device has %d monitors (0 to %d)", idx, len(monitors), len(monitors)-1)
	}
	return monitors[idx], nil
}

// downscale shrinks src to maxWidth pixels wide, averaging the source pixels
// each output pixel covers. It never upscales and keeps the aspect ratio.
func downscale(src image.Image, maxWidth int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := sw, sh
	if sw > maxWidth {
		dw = maxWidth
		dh = max(1, (sh*dw+sw/2)/sw)
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for oy := 0; oy < dh; oy++ {
		y0, y1 := oy*sh/dh, max(oy*sh/dh+1, (oy+1)*sh/dh)
		for ox := 0; ox < dw; ox++ {
			x0, x1 := ox*sw/dw, max(ox*sw/dw+1, (ox+1)*sw/dw)
			var r, g, bl, n uint64
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					pr, pg, pb, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
					r, g, bl, n = r+uint64(pr>>8), g+uint64(pg>>8), bl+uint64(pb>>8), n+1
				}
			}
			o := dst.PixOffset(ox, oy)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8((r+n/2)/n), uint8((g+n/2)/n), uint8((bl+n/2)/n), 255
		}
	}
	return dst
}

func screenMimeType(format string) string {
	if format == "png" {
		return "image/png"
	}
	return "image/jpeg"
}

// encodeScreen encodes img and fails with screenshot_too_large above
// screenMaxBytes.
func encodeScreen(img image.Image, format string, quality int) ([]byte, error) {
	var buf bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
	}
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", format, err)
	}
	if buf.Len() > screenMaxBytes {
		return nil, &proto.RPCError{Code: proto.ErrScreenshotTooLarge, Message: fmt.Sprintf("encoded %s is %d bytes, above the %d byte limit: lower max_width or use jpeg", format, buf.Len(), screenMaxBytes)}
	}
	return buf.Bytes(), nil
}
