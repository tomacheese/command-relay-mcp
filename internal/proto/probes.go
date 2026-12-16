package proto

import (
	"strconv"
	"time"
)

// Values of Probes.Sudo.
const (
	SudoAvailable   = "available"
	SudoUnavailable = "unavailable"
)

// Values of Probes.InteractiveSession.
const (
	SessionNone        = "none"
	SessionConsole     = "console"
	SessionLogonScreen = "logon_screen"
	SessionRemote      = "remote"
)

// Values of Probes.ScreenCaptureScope.
const (
	ScopeNone            = "none"
	ScopeNormal          = "normal"
	ScopeSecureOnly      = "secure_only"
	ScopeNormalAndSecure = "normal_and_secure"
)

// Values of Probes.ElevatedInput.
const (
	ElevatedInputAvailable   = "available"
	ElevatedInputUnavailable = "unavailable"
)

// ProbeUnknown is a probe value for every probe: the measurement was
// inconclusive and Reason says why.
const ProbeUnknown = "unknown"

// Probe is one measured fact about a device.
type Probe struct {
	Value  string `json:"value"`
	Reason string `json:"reason,omitempty"`
	// MeasuredAt is an RFC 3339 UTC time.
	MeasuredAt string `json:"measured_at"`
}

// Probes is what an Agent measured about its machine. A nil field means the
// probe does not apply to the Agent's OS or the Agent does not report it.
type Probes struct {
	// Sudo is measured on Linux only.
	Sudo *Probe `json:"sudo,omitempty"`
	// InteractiveSession, ScreenCaptureScope and ElevatedInput are measured on
	// Windows only.
	InteractiveSession *Probe `json:"interactive_session,omitempty"`
	ScreenCaptureScope *Probe `json:"screen_capture_scope,omitempty"`
	ElevatedInput      *Probe `json:"elevated_input,omitempty"`
}

// ProbeStatusMessage is the frame of TypeProbeStatus.
type ProbeStatusMessage struct {
	Type   string `json:"type"`
	Probes Probes `json:"probes"`
}

// IsEmpty reports whether p carries no probe at all.
func (p Probes) IsEmpty() bool {
	return p.Sudo == nil && p.InteractiveSession == nil && p.ScreenCaptureScope == nil && p.ElevatedInput == nil
}

// Sanitized returns p normalized for storage and output: a value outside the
// probe's allowed set becomes unknown, Reason is cut to MaxUpdateTextBytes,
// and MeasuredAt survives only when it is a valid RFC 3339 time (re-emitted in
// UTC). The receiver's probes are not modified.
func (p Probes) Sanitized() Probes {
	return Probes{
		Sudo:               sanitizeProbe(p.Sudo, SudoAvailable, SudoUnavailable),
		InteractiveSession: sanitizeProbe(p.InteractiveSession, SessionNone, SessionConsole, SessionLogonScreen, SessionRemote),
		ScreenCaptureScope: sanitizeProbe(p.ScreenCaptureScope, ScopeNone, ScopeNormal, ScopeSecureOnly, ScopeNormalAndSecure),
		ElevatedInput:      sanitizeProbe(p.ElevatedInput, ElevatedInputAvailable, ElevatedInputUnavailable),
	}
}

func sanitizeProbe(in *Probe, allowed ...string) *Probe {
	if in == nil {
		return nil
	}
	out := *in
	known := out.Value == ProbeUnknown
	for _, v := range allowed {
		known = known || out.Value == v
	}
	if !known {
		if out.Reason == "" {
			out.Reason = "unrecognized value " + strconv.Quote(out.Value)
		}
		out.Value = ProbeUnknown
	}
	out.Reason = truncateUTF8(out.Reason, MaxUpdateTextBytes)
	if t, err := time.Parse(time.RFC3339, out.MeasuredAt); err == nil {
		out.MeasuredAt = t.UTC().Format(time.RFC3339)
	} else {
		out.MeasuredAt = ""
	}
	return &out
}
