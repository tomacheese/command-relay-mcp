package agent

import "testing"

func TestParseProcStat(t *testing.T) {
	const line = "123 (my (weird) proc) S 7 123 123 0 -1 4194304 100 0 0 0 250 50 0 0 20 0 1 0 1000 1234 5 18446744073709551615\n"
	got, err := parseProcStat(line)
	if err != nil {
		t.Fatalf("parseProcStat: %v", err)
	}
	want := procStat{Comm: "my (weird) proc", PPID: 7, UTime: 250, STime: 50, StartTime: 1000}
	if got != want {
		t.Fatalf("parseProcStat = %+v, want %+v", got, want)
	}
}

func TestParseProcStatErrors(t *testing.T) {
	tests := []struct {
		name, in, wantErr string
	}{
		{"no comm", "123 nothing", `stat has no parenthesised comm: "123 nothing"`},
		{"too short", "1 (a) S 0 1", "stat has 3 fields after comm, want more than 19"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseProcStat(tt.in)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseStatm(t *testing.T) {
	got, err := parseStatm("5000 321 100 10 0 400 0\n")
	if err != nil || got != 321 {
		t.Fatalf("parseStatm = %d, %v; want 321, nil", got, err)
	}
	if _, err := parseStatm("5000"); err == nil || err.Error() != `statm has 1 fields, want at least 2: "5000"` {
		t.Fatalf("short statm err = %v", err)
	}
}

func TestJoinCmdline(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"args", "/bin/sh\x00-c\x00echo hi\x00", "/bin/sh -c echo hi"},
		{"empty arg kept", "a\x00\x00b\x00", "a  b"},
		{"kernel thread", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := joinCmdline([]byte(tt.in)); got != tt.want {
				t.Fatalf("joinCmdline(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
