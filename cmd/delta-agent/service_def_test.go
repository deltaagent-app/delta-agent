package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// awkwardDef holds every character a definition has to escape: spaces,
// quotes, a backslash, systemd's % specifiers, a $ that systemd expands on
// a command line, and XML's markup characters.
func awkwardDef() serviceDef {
	return serviceDef{
		Name:   "delta-agent",
		Binary: "/opt/my apps/platform",
		Config: `/home/u/conf "%h" $HOME\x/<config>&.toml`,
		Env: []serviceEnv{
			{"PATH", "/home/u/.local/bin:/opt/a b/bin:/usr/bin"},
			{"LANG", "en_US.UTF-8"},
			{"XDG_DATA_HOME", `/data/%i/$X "q"`},
		},
		Log:  "/home/u/data 100%/server.log",
		Home: "/home/u",
	}
}

func TestSystemdUnitRoundTrip(t *testing.T) {
	for _, d := range []serviceDef{awkwardDef(), {Name: "delta-agent", Binary: "/usr/bin/delta-agent", Config: "/c.toml", Home: "/h"}} {
		unit := renderSystemdUnit(d)
		got, ok := parseSystemdUnit(unit)
		if !ok {
			t.Fatalf("not read back:\n%s", unit)
		}
		if got.Binary != d.Binary || got.Config != d.Config || got.Log != d.Log || !slices.Equal(got.Env, d.Env) {
			t.Errorf("read back %+v, wrote %+v\n%s", got, d, unit)
		}
	}
}

// The unit's settings that keep agents alive and the drain whole.
func TestSystemdUnitKeepsAgents(t *testing.T) {
	unit := string(renderSystemdUnit(serviceDef{Name: "delta-agent", Binary: "/usr/bin/delta-agent", Config: "/c.toml", Log: "/d/server.log"}))
	for _, want := range []string{
		"ExecStart=/usr/bin/delta-agent serve --config /c.toml\n",
		"KillMode=process\n", "OOMPolicy=continue\n", "Slice=deltaagent.slice\n",
		"Restart=on-failure\n", "WantedBy=default.target\n",
		"StandardOutput=append:/d/server.log\n", "StandardError=append:/d/server.log\n",
		"WorkingDirectory=~\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	want := fmt.Sprintf("TimeoutStopSec=%d\n", int(serviceStopTimeout.Seconds()))
	if !strings.Contains(unit, want) || serviceStopTimeout < orchestrator.ShutdownGrace {
		t.Errorf("the stop timeout %s must outlast serve's drain %s:\n%s", serviceStopTimeout, orchestrator.ShutdownGrace, unit)
	}
	// systemd older than 240 cannot append: the output stays in the journal.
	old := string(renderSystemdUnit(serviceDef{Name: "delta-agent", Binary: "/usr/bin/delta-agent", Config: "/c.toml"}))
	if strings.Contains(old, "StandardOutput") {
		t.Errorf("a unit without a log file names one:\n%s", old)
	}
}

func TestSystemdWords(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/delta-agent": "/usr/bin/delta-agent",
		"/a b":                 `"/a b"`,
		`/a"b`:                 `"/a\"b"`,
		`/a\b`:                 `"/a\\b"`,
		"/a%b":                 `"/a%%b"`,
		"/a$b":                 `"/a$$b"`,
		"":                     `""`,
	} {
		if got := systemdWord(in); got != want {
			t.Errorf("systemdWord(%q) = %s, want %s", in, got, want)
		}
		if in != "" {
			if back := splitSystemdWords(systemdWord(in)); len(back) != 1 || back[0] != in {
				t.Errorf("split(%s) = %q, want [%q]", systemdWord(in), back, in)
			}
		}
	}
}

func TestLaunchdPlistRoundTrip(t *testing.T) {
	for _, d := range []serviceDef{awkwardDef(), {Name: "p2", Binary: "/usr/local/bin/delta-agent", Config: "/c.toml", Home: "/Users/u"}} {
		plist := renderLaunchdPlist(d)
		// It is XML a strict parser reads, which also refuses "--" inside a
		// comment.
		dec := xml.NewDecoder(bytes.NewReader(plist))
		for {
			_, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("not XML: %v\n%s", err, plist)
			}
		}
		got, ok := parseLaunchdPlist(plist)
		if !ok {
			t.Fatalf("not read back:\n%s", plist)
		}
		if got.Name != d.Name || got.Binary != d.Binary || got.Config != d.Config || got.Log != d.Log ||
			got.Home != d.Home || !slices.Equal(got.Env, d.Env) {
			t.Errorf("read back %+v, wrote %+v\n%s", got, d, plist)
		}
	}
}

func TestLaunchdPlistKeepsAgents(t *testing.T) {
	plist := string(renderLaunchdPlist(serviceDef{Name: "delta-agent", Binary: "/b", Config: "/c.toml", Log: "/d/server.log"}))
	for _, want := range []string{
		"<key>Label</key>\n\t<string>local.delta-agent</string>",
		"<key>AbandonProcessGroup</key>\n\t<true/>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>SuccessfulExit</key>\n\t\t<false/>",
		fmt.Sprintf("<key>ExitTimeOut</key>\n\t<integer>%d</integer>", int(serviceStopTimeout.Seconds())),
		"<key>StandardErrorPath</key>\n\t<string>/d/server.log</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist lacks %q:\n%s", want, plist)
		}
	}
}

// A definition Delta Agent did not write is never read as one of its own.
func TestForeignDefinitions(t *testing.T) {
	if _, ok := parseSystemdUnit([]byte("[Service]\nExecStart=/usr/bin/delta-agent serve\n")); ok {
		t.Error("a foreign unit was read as Delta Agent's")
	}
	if _, ok := parseLaunchdPlist([]byte(`<plist><dict><key>Label</key><string>local.delta-agent</string></dict></plist>`)); ok {
		t.Error("a foreign plist was read as Delta Agent's")
	}
}

func TestServiceEnvironment(t *testing.T) {
	env := map[string]string{
		"PATH":          "/data/task-scope/tsk_1/bin:/home/u/.local/bin:/usr/bin",
		"LANG":          "nl_NL.UTF-8",
		"XDG_DATA_HOME": "/srv/data",
		"SECRET":        "never",
		"LC_ALL":        "",
	}
	got := serviceEnvironment(func(k string) string { return env[k] })
	want := []serviceEnv{{"PATH", "/home/u/.local/bin:/usr/bin"}, {"LANG", "nl_NL.UTF-8"}, {"XDG_DATA_HOME", "/srv/data"}}
	if !slices.Equal(got, want) {
		t.Errorf("environment %v, want %v", got, want)
	}
	if err := checkDefValues(serviceDef{Binary: "/b", Config: "/c\n.toml"}); err == nil {
		t.Error("a line break was let into a definition")
	}
}

func TestServiceNames(t *testing.T) {
	for _, ok := range []string{"delta-agent", "delta-agent-2", "p_2.dev"} {
		if checkServiceName(ok) != nil {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", ".hidden", "a/b", "a b", "a@b", strings.Repeat("a", 65)} {
		if checkServiceName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// go test runs a binary go built in a temporary folder, as go run does: the
// service must never be pointed at one.
func TestServiceBinaryRefusesGoRun(t *testing.T) {
	if _, err := serviceBinary("", nil); err == nil || !strings.Contains(err.Error(), "go run") {
		t.Fatalf("a go-build binary was accepted: %v", err)
	}
}

func TestSystemdVersion(t *testing.T) {
	for out, want := range map[string]int{
		"systemd 255 (255.4-1ubuntu8)\n+PAM +AUDIT": 255,
		"systemd 239 (239-74.el8)":                  239,
		"something else":                            0,
		"":                                          0,
	} {
		if got := systemdVersion(out); got != want {
			t.Errorf("systemdVersion(%q) = %d, want %d", out, got, want)
		}
	}
}

func TestParseSystemdShow(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want serviceState
	}{
		{"LoadState=loaded\nActiveState=active\nSubState=running\nMainPID=42\nUnitFileState=enabled\nResult=success\nExecMainStatus=0\n",
			serviceState{Loaded: true, Enabled: true, Running: true, PID: 42}},
		{"LoadState=loaded\nActiveState=failed\nSubState=failed\nMainPID=0\nUnitFileState=enabled\nResult=exit-code\nExecMainStatus=1\n",
			serviceState{Loaded: true, Enabled: true, Failed: true, Detail: "exit-code, exit status 1"}},
		{"LoadState=loaded\nActiveState=activating\nSubState=auto-restart\nMainPID=0\nUnitFileState=disabled\nResult=exit-code\nExecMainStatus=1\n",
			serviceState{Loaded: true, Restarting: true, Detail: "exit-code, exit status 1"}},
		{"LoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\nUnitFileState=\nResult=success\n",
			serviceState{}},
	} {
		if got := parseSystemdShow(tc.out); got != tc.want {
			t.Errorf("parseSystemdShow(%q) = %+v, want %+v", tc.out, got, tc.want)
		}
	}
}

func TestParseLaunchdPrint(t *testing.T) {
	running := "gui/501/local.delta-agent = {\n\tactive count = 1\n\tpath = /Users/u/Library/LaunchAgents/local.delta-agent.plist\n\tstate = running\n\tpid = 812\n\tlast exit code = (never exited)\n}\n"
	if got := parseLaunchdPrint(running); got != (serviceState{Loaded: true, Running: true, PID: 812}) {
		t.Errorf("running: %+v", got)
	}
	crashed := "gui/501/local.delta-agent = {\n\tstate = not running\n\tlast exit code = 1\n}\n"
	if got := parseLaunchdPrint(crashed); got != (serviceState{Loaded: true, Failed: true, Detail: "exit status 1"}) {
		t.Errorf("crashed: %+v", got)
	}
	stopped := "gui/501/local.delta-agent = {\n\tstate = not running\n\tlast exit code = 0\n}\n"
	if got := parseLaunchdPrint(stopped); got != (serviceState{Loaded: true}) {
		t.Errorf("stopped: %+v", got)
	}
	disabled := "disabled services = {\n\t\"com.apple.x\" => enabled\n\t\"local.delta-agent\" => disabled\n}\n"
	if !launchdDisabled(disabled, "local.delta-agent") || launchdDisabled(disabled, "com.apple.x") || launchdDisabled(disabled, "local.other") {
		t.Error("print-disabled misread")
	}
	if !launchdDisabled("\t\"local.delta-agent\" => true\n", "local.delta-agent") {
		t.Error("an older macOS's => true was missed")
	}
}
