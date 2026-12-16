package backend

import "testing"

func TestParseStatGroup(t *testing.T) {
	tests := []struct {
		name       string
		line       string
		wantPgrp   int
		wantZombie bool
		wantOK     bool
	}{
		{"plain", "123 (bash) S 1 123 123 0 -1 4194560", 123, false, true},
		{"comm with spaces and parens", "77 (a (b) c) R 5 4242 4242 0 -1 0", 4242, false, true},
		{"zombie", "9 (sleep) Z 1 9 9 0 -1 0", 9, true, true},
		{"truncated", "9 (sleep) S 1", 0, false, false},
		{"no paren", "garbage", 0, false, false},
		{"non numeric pgrp", "9 (x) S 1 abc 9", 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pgrp, zombie, ok := parseStatGroup(tt.line)
			if pgrp != tt.wantPgrp || zombie != tt.wantZombie || ok != tt.wantOK {
				t.Fatalf("parseStatGroup(%q) = (%d, %v, %v), want (%d, %v, %v)", tt.line, pgrp, zombie, ok, tt.wantPgrp, tt.wantZombie, tt.wantOK)
			}
		})
	}
}
