package backend

import (
	"reflect"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	base := []string{"Path=C:\\Windows", "TEMP=C:\\Users\\a\\Temp", "=C:=C:\\work", "noequals", "ZED=1"}
	got := mergeEnv(base, map[string]string{"temp": `C:\scratch`, "TMP": `C:\scratch`, "EXTRA": "x=y"})
	want := []string{
		`=C:=C:\work`,
		"EXTRA=x=y",
		`Path=C:\Windows`,
		`temp=C:\scratch`,
		`TMP=C:\scratch`,
		"ZED=1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeEnv =\n%q\nwant\n%q", got, want)
	}
}
