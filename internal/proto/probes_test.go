package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProbesSanitizedKeepsAllowedValues(t *testing.T) {
	in := Probes{
		Sudo:               &Probe{Value: SudoUnavailable, Reason: "a password is required", MeasuredAt: "2026-12-16T01:02:03Z"},
		InteractiveSession: &Probe{Value: SessionLogonScreen, MeasuredAt: "2026-12-16T10:02:03+09:00"},
		ScreenCaptureScope: &Probe{Value: ScopeSecureOnly, Reason: "nobody is logged on", MeasuredAt: "2026-12-16T01:02:03Z"},
	}
	got := in.Sanitized()
	if *got.Sudo != *in.Sudo {
		t.Errorf("sudo = %+v, want %+v", *got.Sudo, *in.Sudo)
	}
	if want := (Probe{Value: SessionLogonScreen, MeasuredAt: "2026-12-16T01:02:03Z"}); *got.InteractiveSession != want {
		t.Errorf("session = %+v, want %+v", *got.InteractiveSession, want)
	}
	if *got.ScreenCaptureScope != *in.ScreenCaptureScope {
		t.Errorf("scope = %+v, want %+v", *got.ScreenCaptureScope, *in.ScreenCaptureScope)
	}
}

func TestProbesSanitizedUnknownValue(t *testing.T) {
	cases := []struct {
		name string
		in   Probes
		pick func(Probes) *Probe
		want Probe
	}{
		{"sudo value of another probe", Probes{Sudo: &Probe{Value: SessionConsole}}, func(p Probes) *Probe { return p.Sudo }, Probe{Value: ProbeUnknown, Reason: `unrecognized value "console"`}},
		{"session invented value", Probes{InteractiveSession: &Probe{Value: "rdp"}}, func(p Probes) *Probe { return p.InteractiveSession }, Probe{Value: ProbeUnknown, Reason: `unrecognized value "rdp"`}},
		{"scope keeps own reason", Probes{ScreenCaptureScope: &Probe{Value: "all", Reason: "mine"}}, func(p Probes) *Probe { return p.ScreenCaptureScope }, Probe{Value: ProbeUnknown, Reason: "mine"}},
		{"explicit unknown stays", Probes{Sudo: &Probe{Value: ProbeUnknown, Reason: "timed out"}}, func(p Probes) *Probe { return p.Sudo }, Probe{Value: ProbeUnknown, Reason: "timed out"}},
	}
	for _, c := range cases {
		if got := *c.pick(c.in.Sanitized()); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestProbesSanitizedBoundsReasonAndTime(t *testing.T) {
	long := strings.Repeat("あ", MaxUpdateTextBytes) // 3 bytes per rune
	got := Probes{Sudo: &Probe{Value: SudoAvailable, Reason: long, MeasuredAt: "yesterday"}}.Sanitized()
	if len(got.Sudo.Reason) != MaxUpdateTextBytes-MaxUpdateTextBytes%3 {
		t.Errorf("reason length = %d, want %d", len(got.Sudo.Reason), MaxUpdateTextBytes-MaxUpdateTextBytes%3)
	}
	if got.Sudo.MeasuredAt != "" {
		t.Errorf("measured_at = %q, want empty for an unparseable time", got.Sudo.MeasuredAt)
	}
}

func TestProbesSanitizedDoesNotModifyReceiver(t *testing.T) {
	in := Probes{Sudo: &Probe{Value: "bogus"}}
	_ = in.Sanitized()
	if in.Sudo.Value != "bogus" {
		t.Errorf("receiver modified: %+v", *in.Sudo)
	}
}

func TestProbesIsEmpty(t *testing.T) {
	if !(Probes{}).IsEmpty() {
		t.Error("zero Probes: IsEmpty = false, want true")
	}
	if (Probes{Sudo: &Probe{Value: SudoAvailable}}).IsEmpty() {
		t.Error("Probes with sudo: IsEmpty = true, want false")
	}
}

func TestHelloProbesOmittedWhenNilAndRoundTrip(t *testing.T) {
	data, err := json.Marshal(Hello{Type: TypeHello, DeviceID: "pine"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "probes") {
		t.Errorf("hello without probes = %s, want no probes key", data)
	}
	var old Hello
	if err := json.Unmarshal(data, &old); err != nil || old.Probes != nil {
		t.Fatalf("decode without probes: err=%v probes=%v", err, old.Probes)
	}

	in := Hello{Type: TypeHello, DeviceID: "pine", Probes: &Probes{Sudo: &Probe{Value: SudoAvailable, MeasuredAt: "2026-12-16T01:02:03Z"}}}
	data, _ = json.Marshal(in)
	var got Hello
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Probes == nil || *got.Probes.Sudo != *in.Probes.Sudo || got.Probes.InteractiveSession != nil {
		t.Errorf("round trip = %+v, want %+v", got.Probes, in.Probes)
	}
}

func TestProbeStatusMessageRoundTrip(t *testing.T) {
	in := ProbeStatusMessage{Type: TypeProbeStatus, Probes: Probes{ScreenCaptureScope: &Probe{Value: ScopeNormal, MeasuredAt: "2026-12-16T01:02:03Z"}}}
	data, _ := json.Marshal(in)
	if want := `{"type":"probe_status","probes":{"screen_capture_scope":{"value":"normal","measured_at":"2026-12-16T01:02:03Z"}}}`; string(data) != want {
		t.Errorf("json = %s, want %s", data, want)
	}
}

func TestElevatedInputProbeSanitizeAndIsEmpty(t *testing.T) {
	if (Probes{ElevatedInput: &Probe{Value: ElevatedInputAvailable}}).IsEmpty() {
		t.Error("Probes with only elevated_input: IsEmpty = true, want false")
	}
	got := Probes{ElevatedInput: &Probe{Value: "bogus"}}.Sanitized()
	if want := (Probe{Value: ProbeUnknown, Reason: `unrecognized value "bogus"`}); *got.ElevatedInput != want {
		t.Errorf("elevated_input = %+v, want %+v", *got.ElevatedInput, want)
	}
	keep := Probes{ElevatedInput: &Probe{Value: ElevatedInputUnavailable, Reason: "not installed", MeasuredAt: "2026-12-16T01:02:03Z"}}.Sanitized()
	if want := (Probe{Value: ElevatedInputUnavailable, Reason: "not installed", MeasuredAt: "2026-12-16T01:02:03Z"}); *keep.ElevatedInput != want {
		t.Errorf("elevated_input = %+v, want %+v", *keep.ElevatedInput, want)
	}
}
