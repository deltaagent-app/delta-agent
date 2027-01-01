package taskhome

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
)

// AgentHomesName is the folder with the homes that one agent's tasks share.
const AgentHomesName = "sandbox-homes"

// agentRE is an agent kind that is a folder name as it is.
var agentRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// AgentDir is the home the sandboxed tasks of agent share when its sign-in
// cannot live apart from its home: Claude Code's and OpenCode's own sign-ins,
// and an agent a person added, whose sign-in can be anywhere. No other agent
// is ever given it. It is "" for a kind that cannot name a folder.
func AgentDir(dataDir, agent string) string {
	if dataDir == "" || !agentRE.MatchString(agent) {
		return ""
	}
	return filepath.Join(dataDir, AgentHomesName, agent, homeName)
}

// For is the home a run with recipe has on the machine with dataDir, "" for
// the one every container shares.
func For(dataDir, taskID, agent string, recipe *model.SandboxRecipe) string {
	switch recipe.HomeShared() {
	case "":
		return Dir(dataDir, taskID)
	case model.SandboxSharedAgent:
		return AgentDir(dataDir, agent)
	}
	return ""
}

// MakeAgentHome makes the home that agent's tasks share, if it is not there.
func MakeAgentHome(dataDir, agent string) (Home, error) {
	home := AgentDir(dataDir, agent)
	if home == "" {
		return Home{}, fmt.Errorf("agent kind %q cannot name a home folder", agent)
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		return Home{}, fmt.Errorf("create the home of %s: %w", agent, err)
	}
	Confine(dataDir)
	if err := container.EnsureHome(home); err != nil {
		return Home{}, err
	}
	return Home{Dir: home, Mounts: []container.Mount{{Source: home}}}, nil
}

// prepareAgent is Prepare for a home that the agent's tasks share. Only what
// Claude Code needs to start is known: OpenCode also runs models that need no
// sign-in, and a person's own agent may need none either.
func prepareAgent(req Request) (Home, error) {
	home, err := MakeAgentHome(req.DataDir, req.Agent)
	if err != nil {
		return Home{}, err
	}
	if signedIn, ok := AgentSignedIn(req.DataDir, req.Agent); ok && !signedIn {
		return Home{}, &NoSignInError{Agent: req.Agent}
	}
	return home, nil
}

// maxSettings is the most that is read of an agent's settings file.
const maxSettings = 1 << 20

// AgentSignedIn reports whether the home agent's tasks share holds a sign-in:
// Claude Code's own, or settings that stand in for one. ok is false for an
// agent of which that cannot be told.
func AgentSignedIn(dataDir, agent string) (signedIn, ok bool) {
	home := AgentDir(dataDir, agent)
	if agent != "claude" || home == "" {
		return false, false
	}
	Confine(dataDir)
	info, err := homefs.Stat(filepath.Join(home, ".claude", ".credentials.json"))
	if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return true, true
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// Claude Code says itself what is wrong with a file it cannot read.
		return true, true
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if info, err := homefs.Stat(path); err != nil || info.Size() > maxSettings {
		return false, true
	}
	raw, err := homefs.ReadFile(path)
	var settings struct {
		APIKeyHelper string         `json:"apiKeyHelper"`
		Env          map[string]any `json:"env"`
	}
	if err != nil || json.Unmarshal(raw, &settings) != nil {
		return false, true
	}
	for _, name := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
	} {
		if v, set := settings.Env[name]; set && v != "" {
			return true, true
		}
	}
	return settings.APIKeyHelper != "", true
}
