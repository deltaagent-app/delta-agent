package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The login service's definition: the systemd user unit or launchd agent
// `delta-agent service install` writes. Rendering and parsing are plain text
// work, so both formats are tested on any system.

const serviceMarker = "written by `delta-agent service install`"

// serviceStopTimeout is how long the service manager waits for the server to
// exit before it kills it: serve drains the starts in flight for up to
// ShutdownGrace (a git worktree create, final state writes), plus the margin
// scripts/server.sh gives it.
const serviceStopTimeout = orchestrator.ShutdownGrace + 30*time.Second

// serviceRestartDelay paces restarts after a crash; serviceStartLimit stops
// systemd from restarting a server that fails at once (a config error, a
// port in use) more than this many times in serviceStartWindow.
const (
	serviceRestartDelay = 5 * time.Second
	serviceStartLimit   = 5
	serviceStartWindow  = 2 * time.Minute
	// launchdThrottle is launchd's least wait between two starts.
	launchdThrottle = 10 * time.Second
)

// serviceEnvKeys are the variables the service gets from the shell that
// installs it, when they are set there. A service manager starts the server
// with its own small environment: without the shell's PATH the agent CLIs in
// ~/.local/bin or a Node prefix are not found, and without the XDG folders
// the server would read another config and data directory.
var serviceEnvKeys = []string{
	"PATH", "LANG", "LC_ALL", "LC_CTYPE",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
}

// serviceDef is what one login service runs.
type serviceDef struct {
	// Name is the service's name (platform): the unit delta-agent.service, the
	// launchd label local.delta-agent.
	Name string
	// Binary is the platform executable; Config the config.toml it serves.
	Binary string
	Config string
	// Env holds the variables the server starts with, in serviceEnvKeys
	// order.
	Env []serviceEnv
	// Log is the file the server's output is appended to; empty sends it to
	// the journal (systemd older than 240 cannot append to a file).
	Log string
	// Home is the working directory.
	Home string
}

type serviceEnv struct{ Key, Value string }

// Args is the command line after the binary.
func (d serviceDef) Args() []string {
	return []string{"serve", "--config", d.Config}
}

// serviceNamePattern is what --name accepts: it becomes a file name and a
// unit or label.
var serviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// checkServiceName refuses a name that is not one word of letters, digits,
// dots, dashes and underscores.
func checkServiceName(name string) error {
	if !serviceNamePattern.MatchString(name) {
		return fmt.Errorf("service name %q: use letters, digits, '.', '-' and '_' (at most 64)", name)
	}
	return nil
}

// serviceEnvironment picks serviceEnvKeys from getenv. PATH loses the
// wrapper directories of task scopes, which a shell inside a task's pane has
// first and which go away with the task.
func serviceEnvironment(getenv func(string) string) []serviceEnv {
	var env []serviceEnv
	for _, k := range serviceEnvKeys {
		v := getenv(k)
		if k == "PATH" {
			v = orchestrator.PathWithoutTaskScopes(v)
		}
		if v == "" {
			continue
		}
		env = append(env, serviceEnv{k, v})
	}
	return env
}

// checkDefValues refuses values a definition cannot hold on one line.
func checkDefValues(d serviceDef) error {
	values := []string{d.Binary, d.Config, d.Log, d.Home}
	for _, e := range d.Env {
		values = append(values, e.Value)
	}
	for _, v := range values {
		if strings.ContainsAny(v, "\n\r\x00") {
			return fmt.Errorf("%q has a line break, which a service definition cannot hold", v)
		}
	}
	return nil
}

// --- systemd -----------------------------------------------------------------

// renderSystemdUnit is the user unit for d. Stopping it stops the server
// only (KillMode=process): the terminal host runs in a scope of its own and
// herdr in a session of its own, and either keeps every agent running, as it
// does across scripts/restart.sh.
func renderSystemdUnit(d serviceDef) []byte {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("# Delta Agent's login service, %s.", serviceMarker)
	w("# Run that again to change it; `delta-agent service uninstall` removes it.")
	w("[Unit]")
	w("Description=Delta Agent, the control plane for coding agents")
	w("StartLimitIntervalSec=%d", int(serviceStartWindow.Seconds()))
	w("StartLimitBurst=%d", serviceStartLimit)
	w("")
	w("[Service]")
	w("Type=simple")
	words := make([]string, 0, 4)
	for _, a := range append([]string{d.Binary}, d.Args()...) {
		words = append(words, systemdWord(a))
	}
	w("ExecStart=%s", strings.Join(words, " "))
	w("WorkingDirectory=~")
	for _, e := range d.Env {
		w("Environment=%s", systemdQuote(e.Key+"="+e.Value, false))
	}
	w("# Stopping the service stops the server only: the terminal host or herdr,")
	w("# and every agent in it, keep running.")
	w("KillMode=process")
	w("# A child the kernel ends for memory is no reason to stop the server.")
	w("OOMPolicy=continue")
	w("# The server finishes the starts in flight (a git worktree create) first.")
	w("TimeoutStopSec=%d", int(serviceStopTimeout.Seconds()))
	w("Restart=on-failure")
	w("RestartSec=%d", int(serviceRestartDelay.Seconds()))
	w("Slice=deltaagent.slice")
	if d.Log != "" {
		log := systemdEscape(d.Log, false)
		w("StandardOutput=append:%s", log)
		w("StandardError=append:%s", log)
	}
	w("")
	w("[Install]")
	w("WantedBy=default.target")
	return []byte(b.String())
}

// systemdWord is one word of an ExecStart line: as it is when it needs no
// quoting, else double-quoted.
func systemdWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == '+' || r == '=' || r == ':' || r == ',' || r == '@' ||
			r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return systemdQuote(s, true)
}

// systemdQuote double-quotes s for a unit file. exec marks a command line,
// where a literal $ is written $$.
func systemdQuote(s string, exec bool) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
	return `"` + systemdEscape(s, exec) + `"`
}

// systemdEscape writes a literal % (a specifier otherwise) as %%, and on a
// command line a literal $ as $$.
func systemdEscape(s string, exec bool) string {
	s = strings.ReplaceAll(s, "%", "%%")
	if exec {
		s = strings.ReplaceAll(s, "$", "$$")
	}
	return s
}

// parseSystemdUnit reads back a unit renderSystemdUnit wrote. ok is false
// for a unit Delta Agent did not write.
func parseSystemdUnit(data []byte) (d serviceDef, ok bool) {
	text := string(data)
	if !strings.Contains(text, serviceMarker) {
		return d, false
	}
	for _, line := range strings.Split(text, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found || strings.HasPrefix(key, "#") {
			continue
		}
		switch key {
		case "ExecStart":
			words := splitSystemdWords(value)
			if len(words) == 0 {
				return d, false
			}
			d.Binary = words[0]
			for i := 1; i+1 < len(words); i++ {
				if words[i] == "--config" {
					d.Config = words[i+1]
				}
			}
		case "Environment":
			for _, w := range splitSystemdWords(value) {
				if k, v, ok := strings.Cut(w, "="); ok {
					d.Env = append(d.Env, serviceEnv{k, v})
				}
			}
		case "StandardOutput":
			if p, ok := strings.CutPrefix(value, "append:"); ok {
				d.Log = strings.ReplaceAll(p, "%%", "%")
			}
		}
	}
	return d, d.Binary != ""
}

// splitSystemdWords splits a unit file value into words, undoing the
// quoting systemdWord and systemdQuote apply.
func splitSystemdWords(s string) []string {
	var words []string
	var cur strings.Builder
	in, quote := false, rune(0)
	runes := []rune(s)
	flush := func() {
		if in {
			words = append(words, strings.NewReplacer("%%", "%", "$$", "$").Replace(cur.String()))
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote != 0 && r == '\\' && i+1 < len(runes):
			i++
			cur.WriteRune(runes[i])
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	flush()
	return words
}

// --- launchd -----------------------------------------------------------------

// launchdLabelPrefix makes a service name a launchd label: local.delta-agent.
const launchdLabelPrefix = "local."

// renderLaunchdPlist is the launchd agent for d. launchd ends the job's
// whole process group with it unless AbandonProcessGroup is set; herdr runs
// in a session of its own, and the setting keeps anything else the server
// started.
func renderLaunchdPlist(d serviceDef) []byte {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	str := func(s string) string {
		var e bytes.Buffer
		_ = xml.EscapeText(&e, []byte(s))
		return "<string>" + e.String() + "</string>"
	}
	w(`<?xml version="1.0" encoding="UTF-8"?>`)
	w(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">`)
	w("<!-- Delta Agent's login service, %s.", serviceMarker)
	w("     Run that again to change it; `delta-agent service uninstall` removes it. -->")
	w(`<plist version="1.0">`)
	w("<dict>")
	w("\t<key>Label</key>")
	w("\t%s", str(launchdLabelPrefix+d.Name))
	w("\t<key>ProgramArguments</key>")
	w("\t<array>")
	for _, a := range append([]string{d.Binary}, d.Args()...) {
		w("\t\t%s", str(a))
	}
	w("\t</array>")
	if len(d.Env) > 0 {
		w("\t<key>EnvironmentVariables</key>")
		w("\t<dict>")
		for _, e := range d.Env {
			w("\t\t<key>%s</key>", e.Key)
			w("\t\t%s", str(e.Value))
		}
		w("\t</dict>")
	}
	if d.Home != "" {
		w("\t<key>WorkingDirectory</key>")
		w("\t%s", str(d.Home))
	}
	w("\t<key>RunAtLoad</key>")
	w("\t<true/>")
	w("\t<!-- Started again after a crash, not after delta-agent service stop. -->")
	w("\t<key>KeepAlive</key>")
	w("\t<dict>")
	w("\t\t<key>SuccessfulExit</key>")
	w("\t\t<false/>")
	w("\t</dict>")
	w("\t<key>ThrottleInterval</key>")
	w("\t<integer>%d</integer>", int(launchdThrottle.Seconds()))
	w("\t<!-- The server finishes the starts in flight (a git worktree create) first. -->")
	w("\t<key>ExitTimeOut</key>")
	w("\t<integer>%d</integer>", int(serviceStopTimeout.Seconds()))
	w("\t<!-- Stopping the server leaves herdr, and every agent in it, running. -->")
	w("\t<key>AbandonProcessGroup</key>")
	w("\t<true/>")
	w("\t<!-- No background throttling: herdr and the agents inherit the server's. -->")
	w("\t<key>ProcessType</key>")
	w("\t<string>Interactive</string>")
	if d.Log != "" {
		w("\t<key>StandardOutPath</key>")
		w("\t%s", str(d.Log))
		w("\t<key>StandardErrorPath</key>")
		w("\t%s", str(d.Log))
	}
	w("</dict>")
	w("</plist>")
	return []byte(b.String())
}

// parseLaunchdPlist reads back a plist renderLaunchdPlist wrote. ok is false
// for one Delta Agent did not write.
func parseLaunchdPlist(data []byte) (d serviceDef, ok bool) {
	if !bytes.Contains(data, []byte(serviceMarker)) {
		return d, false
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	// The top-level dict's keys, and the values that matter.
	var key string
	depth := 0
	var args []string
	var envKey string
	inArgs, inEnv := false, false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return d, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "dict":
				depth++
				inEnv = depth == 2 && key == "EnvironmentVariables"
			case "array":
				inArgs = depth == 1 && key == "ProgramArguments"
			case "key":
				var k string
				if dec.DecodeElement(&k, &t) != nil {
					return d, false
				}
				if depth == 1 {
					key = k
				} else if inEnv {
					envKey = k
				}
			case "string":
				var s string
				if dec.DecodeElement(&s, &t) != nil {
					return d, false
				}
				switch {
				case inArgs:
					args = append(args, s)
				case inEnv && envKey != "":
					d.Env = append(d.Env, serviceEnv{envKey, s})
					envKey = ""
				case depth == 1 && key == "Label":
					d.Name = strings.TrimPrefix(s, launchdLabelPrefix)
				case depth == 1 && key == "StandardOutPath":
					d.Log = s
				case depth == 1 && key == "WorkingDirectory":
					d.Home = s
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "dict":
				depth--
				inEnv = false
			case "array":
				inArgs = false
			}
		}
	}
	if len(args) == 0 {
		return d, false
	}
	d.Binary = args[0]
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "--config" {
			d.Config = args[i+1]
		}
	}
	return d, true
}

// --- the binary ----------------------------------------------------------------

// serviceBinary is the executable the service runs: the path this command
// was started as when it names this same file, so a package manager's link
// (/opt/homebrew/bin/delta-agent, /usr/local/bin/delta-agent) keeps naming the
// current version after an upgrade, else the executable itself. A binary go
// run built in a temporary folder is refused: it is gone after the run.
func serviceBinary(arg0 string, lookPath func(string) (string, error)) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the delta-agent binary: %w", err)
	}
	path := self
	if arg0 != "" {
		p := arg0
		if !strings.ContainsRune(p, filepath.Separator) {
			p, err = lookPath(p)
		}
		if err == nil {
			if abs, err := filepath.Abs(p); err == nil && sameFile(abs, self) {
				path = abs
			}
		}
	}
	if strings.Contains(self, string(filepath.Separator)+"go-build") {
		return "", errors.New("this is a temporary binary `go run` built; install the service from a built one (make build writes bin/delta-agent)")
	}
	return path, nil
}

// systemdVersion reads the major version from `systemctl --version`'s first
// line ("systemd 255 (255.4-1)"), or 0.
func systemdVersion(out string) int {
	first, _, _ := strings.Cut(out, "\n")
	fields := strings.Fields(first)
	if len(fields) < 2 || fields[0] != "systemd" {
		return 0
	}
	n, _ := strconv.Atoi(fields[1])
	return n
}
