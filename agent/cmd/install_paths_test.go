package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestParseInstallFlags(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    installOptions
		wantErr string
	}{
		{"defaults to system", nil, installOptions{Account: "system"}, ""},
		{"explicit system", []string{"--account", "system"}, installOptions{Account: "system"}, ""},
		{"user with password env", []string{"--account=user", "--password-env", "RELAY_PW"}, installOptions{Account: "user", PasswordEnv: "RELAY_PW"}, ""},
		{"user with explicit name", []string{"--account", "user", "--user", `HOST\alice`, "--password-env", "RELAY_PW"}, installOptions{Account: "user", User: `HOST\alice`, PasswordEnv: "RELAY_PW"}, ""},
		{"user without password env", []string{"--account", "user"}, installOptions{}, "--account user requires --password-env, the name of an environment variable holding the account password"},
		{"system with password env", []string{"--password-env", "X"}, installOptions{}, "--user and --password-env are only valid with --account user"},
		{"unknown account", []string{"--account", "admin"}, installOptions{}, `--account must be "system" or "user", got "admin"`},
		{"stray argument", []string{"extra"}, installOptions{}, `unexpected argument "extra"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseInstallFlags(c.args)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("error = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Fatalf("options = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestInstallDirs(t *testing.T) {
	install, data, err := installDirs("system", `C:\Program Files`, `C:\ProgramData`, "")
	if err != nil || install != `C:\Program Files\command-relay-agent` || data != `C:\ProgramData\command-relay-agent` {
		t.Fatalf("system dirs = %q, %q, %v", install, data, err)
	}

	install, data, err = installDirs("user", "", "", `C:\Users\alice\AppData\Local\`)
	if err != nil || install != `C:\Users\alice\AppData\Local\command-relay-agent\bin` || data != `C:\Users\alice\AppData\Local\command-relay-agent\data` {
		t.Fatalf("user dirs = %q, %q, %v", install, data, err)
	}
}

func TestInstallDirs_Errors(t *testing.T) {
	if _, _, err := installDirs("system", "", `C:\ProgramData`, ""); err == nil || err.Error() != "ProgramFiles and ProgramData must be set" {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := installDirs("user", "", "", ""); err == nil || err.Error() != "LOCALAPPDATA must be set" {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := installDirs("root", "", "", ""); err == nil || err.Error() != `unknown account type "root"` {
		t.Fatalf("error = %v", err)
	}
}

func TestServiceEnv(t *testing.T) {
	environ := []string{
		"DEVICE_ID=pc-1", "DEVICE_SECRET=s3cret", "GATEWAY_URL=wss://gw.example/agent/ws",
		"AUTO_UPDATE_ENABLED=false", "PATH=C:\\Windows", "UNRELATED=1", "DEFAULT_SHELL=",
	}
	got, err := serviceEnv(environ, `C:\ProgramData\command-relay-agent`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"DEVICE_ID=pc-1", "DEVICE_SECRET=s3cret", "GATEWAY_URL=wss://gw.example/agent/ws",
		"AUTO_UPDATE_ENABLED=false",
		`HISTORY_DB_PATH=C:\ProgramData\command-relay-agent\history.db`,
		`LOG_FILE_PATH=C:\ProgramData\command-relay-agent\agent.log`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serviceEnv = %q, want %q", got, want)
	}
}

func TestServiceEnv_KeepsExplicitPaths(t *testing.T) {
	environ := []string{
		"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c",
		`HISTORY_DB_PATH=D:\h.db`, `LOG_FILE_PATH=D:\a.log`,
	}
	got, err := serviceEnv(environ, `C:\data`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c", `HISTORY_DB_PATH=D:\h.db`, `LOG_FILE_PATH=D:\a.log`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serviceEnv = %q, want %q", got, want)
	}
}

func TestServiceEnv_PassesCommandReadRoots(t *testing.T) {
	environ := []string{"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c", `COMMAND_READ_ROOTS=D:\repos;E:\data`}
	got, err := serviceEnv(environ, `C:\data`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c",
		`HISTORY_DB_PATH=C:\data\history.db`, `LOG_FILE_PATH=C:\data\agent.log`, `COMMAND_READ_ROOTS=D:\repos;E:\data`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serviceEnv = %q, want %q", got, want)
	}
}

func TestServiceEnv_RequiresIdentity(t *testing.T) {
	for _, missing := range []string{"DEVICE_ID", "DEVICE_SECRET", "GATEWAY_URL"} {
		environ := []string{"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c"}
		var kept []string
		for _, e := range environ {
			if !strings.HasPrefix(e, missing+"=") {
				kept = append(kept, e)
			}
		}
		_, err := serviceEnv(kept, `C:\data`)
		if want := "required env var " + missing + " not set"; err == nil || err.Error() != want {
			t.Fatalf("missing %s: error = %v, want %q", missing, err, want)
		}
	}
}

func TestInvokingUserName(t *testing.T) {
	cases := []struct {
		name, uid, username, want string
	}{
		{"SYSTEM maps to its usable name", "S-1-5-18", `WORKGROUP\HOST$`, `NT AUTHORITY\SYSTEM`},
		{"ordinary account is unchanged", "S-1-5-21-1-2-3-1001", `HOST\alice`, `HOST\alice`},
		{"empty uid is unchanged", "", `HOST\alice`, `HOST\alice`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := invokingUserName(c.uid, c.username); got != c.want {
				t.Fatalf("invokingUserName(%q, %q) = %q, want %q", c.uid, c.username, got, c.want)
			}
		})
	}
}

func TestServiceEnv_CopiesTheSecondGateway(t *testing.T) {
	env, err := serviceEnv([]string{"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c", "GATEWAY_URL_2=d", "DEVICE_SECRET_2=e"}, `C:\data`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GATEWAY_URL_2=d", "DEVICE_SECRET_2=e"} {
		if !slices.Contains(env, want) {
			t.Errorf("env = %q, want %q", env, want)
		}
	}
}

func TestServiceEnv_RejectsAnUnusableSecondGateway(t *testing.T) {
	base := []string{"DEVICE_ID=a", "DEVICE_SECRET=s3cret", "GATEWAY_URL=wss://gw.example/agent/ws"}
	for want, extra := range map[string][]string{
		"GATEWAY_URL_2 is set without DEVICE_SECRET_2": {"GATEWAY_URL_2=wss://b.example/agent/ws"},
		"GATEWAY_URL_2 must differ from GATEWAY_URL":   {"GATEWAY_URL_2=wss://gw.example/agent/ws", "DEVICE_SECRET_2=0ther"},
	} {
		if _, err := serviceEnv(append(extra, base...), `C:\data`); err == nil || err.Error() != want {
			t.Errorf("serviceEnv error = %v, want %q", err, want)
		}
	}
	if _, err := serviceEnv(append([]string{"DEVICE_SECRET_2=0ther"}, base...), `C:\data`); err != nil {
		t.Errorf("DEVICE_SECRET_2 alone: %v", err)
	}
}

func TestEnvEntry_ReadsBackStoredSettings(t *testing.T) {
	env, err := serviceEnv([]string{"DEVICE_ID=a", "DEVICE_SECRET=b", "GATEWAY_URL=c", "GATEWAY_URL_2=d=1", "DEVICE_SECRET_2=e"}, `C:\data`)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"GATEWAY_URL": "c", "GATEWAY_URL_2": "d=1", "DEVICE_SECRET_2": "e", "DEFAULT_SHELL": ""} {
		if got := envEntry(env, name); got != want {
			t.Errorf("envEntry(%s) = %q, want %q", name, got, want)
		}
	}
}
