package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// claudeImportsQuestion is the text of Claude's "Allow external CLAUDE.md file
// imports?" question as herdr's lower-cased rules match it. A local override
// adds a rule for it (docs/notes/herdr.md, "Questions herdr reports as idle").
const claudeImportsQuestion = "allow external claude.md file imports"

// agentManifest is one entry of herdr server agent-manifests --json.
type agentManifest struct {
	Agent                string `json:"agent"`
	ActiveVersion        string `json:"active_version"`
	CachedRemoteVersion  string `json:"cached_remote_version"`
	LocalOverrideShadows bool   `json:"local_override_shadowing_remote"`
	Source               string `json:"source"`
	SourceKind           string `json:"source_kind"`
	RemoteUpdateResult   string `json:"remote_update_result"`
}

type agentManifestStatus struct {
	Result struct {
		Manifests []agentManifest `json:"manifests"`
	} `json:"result"`
}

// checkClaudeManifest reports a local herdr override of the Claude detection
// rules. While it exists herdr ignores its downloaded Claude rules, so fixes
// for other Claude dialogs stop arriving unnoticed. Everything here is a note:
// an older herdr without the command, or a remote session, is not a failure.
func checkClaudeManifest(ctx context.Context, h config.HerdrConfig) (health.Check, bool) {
	if h.Remote != "" {
		return health.Check{}, false // The manifests live on the remote host.
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, h.Binary, "--session", h.Session,
		"server", "agent-manifests", "--json").Output()
	var line health.Line
	if err != nil {
		line = health.Line{Status: health.Info, Msg: msgRulesUnreadHerdr, Args: i18n.Args{"error": err.Error()}}
	} else {
		line = claudeManifestLine(out, os.ReadFile)
	}
	return claudeManifestCheck(line), true
}

// claudeManifestCheck is the check a line about herdr's Claude rules makes.
func claudeManifestCheck(line health.Line) health.Check {
	c := health.Check{ID: "runtime.claude_rules", Group: health.GroupRuntime, Status: line.Status}
	c.Title, c.TitleMsg = msgRulesTitle.Say(nil)
	c.Summary, c.SummaryMsg = line.Say()
	if line.Status == health.Warn {
		c.Explain, c.ExplainMsg = msgRulesStaleExplain.Say(nil)
		c.Fix = health.NewFix(msgRulesStaleFix, nil).WithCommand("herdr server reload-agent-manifests")
	}
	return c
}

// herdr's Claude rules check. herdr is a program and herdr server
// reload-agent-manifests a command: they stay. The docs note's title
// ("Questions herdr reports as idle") is the English heading it links to.
var (
	msgRulesTitle = i18n.Define("server.health.runtime.claudeRules.title", "herdr's Claude rules",
		"Settings › Health: the title of the check of herdr's rules for recognising Claude Code's dialogs. herdr is a program: keep its name.")
	msgRulesUnreadHerdr = i18n.Define("server.health.runtime.claudeRules.unread.herdr",
		"herdr claude rules not read (herdr server agent-manifests: {error})",
		"Settings › Health: a check's finding, in lower case like the other findings. herdr server agent-manifests is a command: keep it. {error} is the raw error, in English.")
	msgRulesUnreadJSON = i18n.Define("server.health.runtime.claudeRules.unread.json", "herdr claude rules not read (agent-manifests: {error})",
		"Settings › Health: a check's finding. agent-manifests is a command: keep it. {error} is the raw error, in English.")
	msgRulesNone = i18n.Define("server.health.runtime.claudeRules.none", "herdr has no claude detection rules",
		"Settings › Health: a check's finding. claude is the agent's name: keep it.")
	msgRulesOK = i18n.Define("server.health.runtime.claudeRules.ok", "herdr claude rules {version} ({source})",
		"Settings › Health: a check's finding. {version} is the rules' version; {source} is where herdr took them from, in herdr's words (remote, local override).")
	msgRulesImports = i18n.Define("server.health.runtime.claudeRules.imports",
		"herdr claude rules: herdr's own rules {remote, select, unknown {(unknown version)} other {{remote}}} now detect the external-imports question; "+
			"delete the local override {source} and run herdr server reload-agent-manifests (see docs/notes/herdr.md, \"Questions herdr reports as idle\")",
		"Settings › Health: a check's finding. {remote} is a version; {source} a file path. Keep the command, the file path and the quoted heading as they are.")
	msgRulesBehind = i18n.Define("server.health.runtime.claudeRules.behind",
		"herdr claude rules: local override {source} holds {active} while herdr downloaded {remote}; "+
			"rebuild the override from the new rules (see docs/notes/herdr.md, \"Questions herdr reports as idle\")",
		"Settings › Health: a check's finding. {active} and {remote} are versions; {source} a file path. Keep the file path and the quoted heading as they are.")
	msgRulesOverride = i18n.Define("server.health.runtime.claudeRules.override",
		"herdr claude rules {active} (local override {source}, current with herdr's {remote, select, unknown {(unknown version)} other {{remote}}})",
		"Settings › Health: a check's finding. {active} and {remote} are versions; {source} a file path.")
	msgRulesStaleExplain = i18n.Define("server.health.runtime.claudeRules.stale.explain",
		"herdr recognises Claude's dialogs by these rules; while a stale local override shadows them, "+
			"fixes for other dialogs stop arriving and those dialogs can go unnoticed.",
		"Settings › Health: what a stale local override of herdr's rules means. herdr is a program: keep its name.")
	msgRulesStaleFix = i18n.Define("server.health.runtime.claudeRules.stale.fix",
		"Update or delete the local override (docs/notes/herdr.md), then reload herdr's rules",
		"Settings › Health: a fix; the reload command is shown beside it. Keep the file path.")
)

// claudeManifestReport turns the agent-manifests JSON into one doctor line.
// readFile reads herdr's cached remote Claude rules.
func claudeManifestReport(raw []byte, readFile func(string) ([]byte, error)) string {
	return claudeManifestLine(raw, readFile).String()
}

// claudeManifestLine is claudeManifestReport's line with its message.
func claudeManifestLine(raw []byte, readFile func(string) ([]byte, error)) health.Line {
	var st agentManifestStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return health.Line{Status: health.Info, Msg: msgRulesUnreadJSON, Args: i18n.Args{"error": err.Error()}}
	}
	var claude *agentManifest
	remoteDir := ""
	for i := range st.Result.Manifests {
		m := &st.Result.Manifests[i]
		if m.Agent == "claude" {
			claude = m
		}
		if p, ok := strings.CutPrefix(m.Source, "remote:"); ok && remoteDir == "" {
			remoteDir = filepath.Dir(p)
		}
	}
	if claude == nil {
		return health.Line{Status: health.Info, Msg: msgRulesNone}
	}
	if !claude.LocalOverrideShadows {
		return health.Line{Status: health.OK, Msg: msgRulesOK,
			Args: i18n.Args{"version": claude.ActiveVersion, "source": claude.SourceKind}}
	}
	if remoteDir == "" {
		if dir, err := herdrRemoteManifestDir(); err == nil {
			remoteDir = dir
		}
	}
	args := i18n.Args{"active": claude.ActiveVersion, "remote": orUnknown(claude.CachedRemoteVersion), "source": claude.Source}
	if remoteDir != "" {
		remote, err := readFile(filepath.Join(remoteDir, "claude.toml"))
		if err == nil && strings.Contains(strings.ToLower(string(remote)), claudeImportsQuestion) {
			return health.Line{Status: health.Warn, Msg: msgRulesImports, Args: args}
		}
	}
	if compareManifestVersions(claude.CachedRemoteVersion, claude.ActiveVersion) > 0 {
		return health.Line{Status: health.Warn, Msg: msgRulesBehind, Args: args}
	}
	return health.Line{Status: health.OK, Msg: msgRulesOverride, Args: args}
}

// herdrRemoteManifestDir is where herdr caches downloaded detection rules.
func herdrRemoteManifestDir() (string, error) {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "herdr", "agent-detection", "remote"), nil
}

// compareManifestVersions compares dotted versions such as 2026.10.11.1
// field by field, numerically where both fields are numbers. An empty
// version is the lowest.
func compareManifestVersions(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y string
		if i < len(as) {
			x = as[i]
		}
		if i < len(bs) {
			y = bs[i]
		}
		xn, xerr := strconv.Atoi(x)
		yn, yerr := strconv.Atoi(y)
		switch {
		case xerr == nil && yerr == nil:
			if xn != yn {
				if xn < yn {
					return -1
				}
				return 1
			}
		case x != y:
			return strings.Compare(x, y)
		}
	}
	return 0
}

// orUnknown is a version for a message that words a missing one: "unknown"
// selects "(unknown version)".
func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
