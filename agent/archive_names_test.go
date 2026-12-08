package agent

import "testing"

func TestValidateArchiveName(t *testing.T) {
	tests := []struct {
		name    string
		isDir   bool
		windows bool
		want    string
		wantErr string
	}{
		{name: "a/b.txt", want: "a/b.txt"},
		{name: "./a/b.txt", want: "a/b.txt"},
		{name: "a/", isDir: true, want: "a"},
		{name: "./a/b/", isDir: true, want: "a/b"},
		{name: "a", isDir: true, want: "a"},
		{name: "a..b/c", want: "a..b/c"},
		{name: "a:b", want: "a:b"},
		{name: "a. b/c", want: "a. b/c"},
		{name: "", wantErr: `entry name "" is empty`},
		{name: "./", isDir: true, wantErr: `entry name "./" is empty`},
		{name: "/abs/evil", wantErr: `entry name "/abs/evil" is absolute`},
		{name: "../evil", wantErr: `entry name "../evil" contains a .. element`},
		{name: "a/../../evil", wantErr: `entry name "a/../../evil" contains a .. element`},
		{name: "a/../b", wantErr: `entry name "a/../b" contains a .. element`},
		{name: "..", isDir: true, wantErr: `entry name ".." contains a .. element`},
		{name: "a//b", wantErr: `entry name "a//b" has an empty path element`},
		{name: "a//", isDir: true, wantErr: `entry name "a//" has a trailing slash on a file or an empty element`},
		{name: "a/", wantErr: `entry name "a/" has a trailing slash on a file or an empty element`},
		{name: `C:\evil`, wantErr: `entry name "C:\\evil" contains a backslash`},
		{name: `a\..\evil`, wantErr: `entry name "a\\..\\evil" contains a backslash`},
		{name: "a\x00b", wantErr: `entry name "a\x00b" contains a NUL byte`},
		{name: "C:/evil", windows: true, wantErr: `entry name "C:/evil" contains a colon`},
		{name: "a/b:stream", windows: true, wantErr: `entry name "a/b:stream" contains a colon`},
		{name: "a./b", windows: true, wantErr: `entry name "a./b" has an element ending in a dot or a space`},
		{name: "a/b ", windows: true, wantErr: `entry name "a/b " has an element ending in a dot or a space`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateArchiveName(tt.name, tt.isDir, tt.windows)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("validateArchiveName(%q) error = %v, want %q", tt.name, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("validateArchiveName(%q) = %q, %v; want %q", tt.name, got, err, tt.want)
			}
		})
	}
}
