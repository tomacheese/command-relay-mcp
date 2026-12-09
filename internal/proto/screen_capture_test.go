package proto

import (
	"encoding/json"
	"testing"
)

func TestScreenCaptureResultJSONFieldNames(t *testing.T) {
	res := ScreenCaptureResult{
		Format: "jpeg", MimeType: "image/jpeg", Desktop: "default", SessionID: 1,
		Monitor:         ScreenMonitor{Index: 1, Primary: false, Left: -1920, Top: 0, Width: 1920, Height: 1080},
		Monitors:        []ScreenMonitor{{Index: 0, Primary: true, Left: 0, Top: 0, Width: 2560, Height: 1440}},
		DPIScalePercent: 150, OriginalWidth: 1920, OriginalHeight: 1080, Width: 960, Height: 540, Bytes: 3,
		Data: []byte("abc"),
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"format":"jpeg","mime_type":"image/jpeg","desktop":"default","session_id":1,` +
		`"monitor":{"index":1,"primary":false,"left":-1920,"top":0,"width":1920,"height":1080},` +
		`"monitors":[{"index":0,"primary":true,"left":0,"top":0,"width":2560,"height":1440}],` +
		`"dpi_scale_percent":150,"original_width":1920,"original_height":1080,"width":960,"height":540,"bytes":3,"data":"YWJj"}`
	if string(raw) != want {
		t.Fatalf("json = %s\nwant   %s", raw, want)
	}
	var back ScreenCaptureResult
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Data) != "abc" || back.Monitor.Left != -1920 {
		t.Fatalf("round trip = %+v", back)
	}
}

func TestScreenCaptureParamsOmitDefaults(t *testing.T) {
	raw, err := json.Marshal(ScreenCaptureParams{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{}` {
		t.Fatalf("empty params = %s, want {}", raw)
	}
}
