package main

import (
	"reflect"
	"testing"
)

func TestElevatedInputDirs(t *testing.T) {
	install, data, err := elevatedInputDirs(`C:\Program Files`, `C:\ProgramData\`)
	if err != nil || install != `C:\Program Files\Command Relay Elevated Input` || data != `C:\ProgramData\Command Relay Elevated Input` {
		t.Fatalf("dirs = %q, %q, %v", install, data, err)
	}
	for _, c := range [][2]string{{"", `C:\ProgramData`}, {`C:\Program Files`, ""}} {
		if _, _, err := elevatedInputDirs(c[0], c[1]); err == nil || err.Error() != "ProgramFiles and ProgramData must be set" {
			t.Errorf("elevatedInputDirs(%q, %q) error = %v", c[0], c[1], err)
		}
	}
}

func TestElevatedInputEnv(t *testing.T) {
	got := elevatedInputEnv("S-1-5-21-1-2-3-1001", `C:\Users\a\agent.exe`, `C:\ProgramData\x\service.log`)
	want := []string{
		"ELEVATED_INPUT_ALLOWED_SID=S-1-5-21-1-2-3-1001",
		`ELEVATED_INPUT_AGENT_EXE=C:\Users\a\agent.exe`,
		`LOG_FILE_PATH=C:\ProgramData\x\service.log`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %q, want %q", got, want)
	}
}

func TestParseElevatedInputArgs(t *testing.T) {
	if err := parseElevatedInputArgs("install-elevated-input", nil); err != nil {
		t.Errorf("no arguments: %v", err)
	}
	if err := parseElevatedInputArgs("install-elevated-input", []string{"--account", "user"}); err == nil || err.Error() != `install-elevated-input takes no arguments, got "--account"` {
		t.Errorf("with arguments: %v", err)
	}
}

func TestElevatedInputDataSDDL(t *testing.T) {
	if got, want := elevatedInputDataSDDL("S-1-5-21-1-2-3-1001"), "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FR;;;S-1-5-21-1-2-3-1001)"; got != want {
		t.Errorf("sddl = %q, want %q", got, want)
	}
}

func TestAccountLookupName(t *testing.T) {
	for in, want := range map[string]string{
		`.\vmvadmin`:         "vmvadmin",
		`HOST\alice`:         `HOST\alice`,
		`alice@corp.example`: "alice@corp.example",
		`vmvadmin`:           "vmvadmin",
	} {
		if got := accountLookupName(in); got != want {
			t.Errorf("accountLookupName(%q) = %q, want %q", in, got, want)
		}
	}
}
