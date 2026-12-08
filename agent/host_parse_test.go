package agent

import (
	"reflect"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestParseUptime(t *testing.T) {
	got, err := parseUptime("12345.67 9999.00\n")
	if err != nil || got != 12345 {
		t.Fatalf("parseUptime = %d, %v; want 12345, nil", got, err)
	}
	for _, bad := range []string{"", "\n", "abc 1", "-1.0 2"} {
		if _, err := parseUptime(bad); err == nil {
			t.Errorf("parseUptime(%q) succeeded, want error", bad)
		}
	}
}

func TestParseLoadAvg(t *testing.T) {
	got, err := parseLoadAvg("0.52 0.58 0.59 1/467 12345\n")
	want := proto.HostLoadAverage{One: 0.52, Five: 0.58, Fifteen: 0.59}
	if err != nil || got != want {
		t.Fatalf("parseLoadAvg = %+v, %v; want %+v, nil", got, err, want)
	}
	for _, bad := range []string{"", "0.1 0.2", "0.1 x 0.3"} {
		if _, err := parseLoadAvg(bad); err == nil {
			t.Errorf("parseLoadAvg(%q) succeeded, want error", bad)
		}
	}
}

func TestParseMemInfo(t *testing.T) {
	got, err := parseMemInfo("MemTotal:       16384 kB\nMemFree:         1000 kB\nMemAvailable:    8192 kB\nBuffers:            1 kB\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := (proto.HostMemory{TotalBytes: 16777216, AvailableBytes: 8388608}); got != want {
		t.Fatalf("parseMemInfo = %+v, want %+v", got, want)
	}

	for _, bad := range []string{
		"", "MemFree: 1 kB\n", "MemTotal: abc kB\nMemAvailable: 1 kB\n", "MemTotal: 5\nMemAvailable: 1 kB\n", "MemTotal: 5 MB\nMemAvailable: 1 kB\n",
		"MemTotal:       16384 kB\nMemFree:         1000 kB\n", "MemAvailable: 1 kB\n",
	} {
		if _, err := parseMemInfo(bad); err == nil {
			t.Errorf("parseMemInfo(%q) succeeded, want error", bad)
		}
	}
}

func TestParseOSRelease(t *testing.T) {
	for name, tc := range map[string]struct{ data, wantName, wantVersion string }{
		"quoted":         {"PRETTY_NAME=\"Ubuntu 24.04 LTS\"\nNAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\n", "Ubuntu", "24.04"},
		"unquoted":       {"NAME=Debian\nVERSION_ID=12\n", "Debian", "12"},
		"single quoted":  {"NAME='Alpine Linux'\nVERSION_ID='3.20.3'\n", "Alpine Linux", "3.20.3"},
		"rolling":        {"NAME=\"Arch Linux\"\nID=arch\n", "Arch Linux", ""},
		"empty":          {"", "", ""},
		"comments only":  {"# comment\n\n", "", ""},
		"similar key":    {"ID_LIKE=debian\nVERSION_ID_X=1\nNAME=\"X\"\n", "X", ""},
		"crlf trimmed":   {"NAME=\"Ubuntu\"\r\nVERSION_ID=\"24.04\"\r\n", "Ubuntu", "24.04"},
		"unbalanced key": {"NAME=\"Ubuntu\nVERSION_ID=1\n", "\"Ubuntu", "1"},
	} {
		gotName, gotVersion := parseOSRelease(tc.data)
		if gotName != tc.wantName || gotVersion != tc.wantVersion {
			t.Errorf("%s: parseOSRelease = %q, %q; want %q, %q", name, gotName, gotVersion, tc.wantName, tc.wantVersion)
		}
	}
}

const mountInfoFixture = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
23 22 0:5 / /proc rw,nosuid shared:2 - proc proc rw
24 22 0:21 / /sys/fs/cgroup rw shared:3 - cgroup2 cgroup2 rw
25 22 7:0 / /snap/core rw - squashfs /dev/loop0 ro
26 22 8:1 /srv /srv/bind rw shared:1 - ext4 /dev/sda1 rw
27 22 8:2 / /mnt/with\040space rw - xfs /dev/sdb1 rw
28 22 0:30 / /run rw,nosuid - tmpfs tmpfs rw
29 22 0:31 / /var/lib/docker/overlay2/x/merged rw - overlay overlay rw
`

func TestParseMountInfo(t *testing.T) {
	got, err := parseMountInfo(mountInfoFixture)
	if err != nil {
		t.Fatal(err)
	}
	want := []mountEntry{
		{Device: "8:1", MountPoint: "/", FSType: "ext4"},
		{Device: "8:2", MountPoint: "/mnt/with space", FSType: "xfs"},
		{Device: "0:30", MountPoint: "/run", FSType: "tmpfs"},
		{Device: "0:31", MountPoint: "/var/lib/docker/overlay2/x/merged", FSType: "overlay"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseMountInfo = %+v, want %+v", got, want)
	}
}

func TestParseMountInfoKeepsOptionalFieldsAndFirstDeviceMount(t *testing.T) {
	got, err := parseMountInfo("30 1 8:1 / /b rw shared:1 master:2 - ext4 /dev/sda1 rw\n31 1 8:1 / /a rw - ext4 /dev/sda1 rw\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []mountEntry{{Device: "8:1", MountPoint: "/b", FSType: "ext4"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseMountInfo = %+v, want %+v", got, want)
	}
}

func TestParseMountInfoKeepsOnlyTheVisibleMountAtAPath(t *testing.T) {
	got, err := parseMountInfo("30 1 8:1 / /data rw - ext4 /dev/sda1 rw\n31 1 8:2 / /data rw - xfs /dev/sdb1 rw\n32 1 8:3 / /other rw - ext4 /dev/sdc1 rw\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []mountEntry{
		{Device: "8:2", MountPoint: "/data", FSType: "xfs"},
		{Device: "8:3", MountPoint: "/other", FSType: "ext4"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseMountInfo = %+v, want %+v (the hidden 8:1 mount must not appear)", got, want)
	}
}

func TestParseMountInfoRejectsMalformedLines(t *testing.T) {
	for _, bad := range []string{"36 35 98:0 /mnt1 /mnt2 rw\n", "36 35 98:0 /mnt1 /mnt2 rw - \n", "garbage\n"} {
		if _, err := parseMountInfo(bad); err == nil {
			t.Errorf("parseMountInfo(%q) succeeded, want error", bad)
		}
	}
}

func TestUnescapeMountField(t *testing.T) {
	for in, want := range map[string]string{
		`/plain`:         "/plain",
		`/a\040b`:        "/a b",
		`/t\011ab\012n`:  "/t\tab\nn",
		`/back\134slash`: `/back\slash`,
		`/trailing\04`:   `/trailing\04`,
	} {
		if got := unescapeMountField(in); got != want {
			t.Errorf("unescapeMountField(%q) = %q, want %q", in, got, want)
		}
	}
}
