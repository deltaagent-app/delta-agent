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

// ClaudeAccountsName is the folder, in a home that several Claude accounts
// share, with one folder for each added account that signed in there.
const ClaudeAccountsName = ".claude-accounts"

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
	if signedIn, ok := AgentSignedIn(req.DataDir, req.Agent, req.Account); ok && !signedIn {
		return Home{}, &NoSignInError{Agent: req.Agent, Account: req.Account}
	}
	return home, nil
}

// maxSettings is the most that is read of an agent's settings file.
const maxSettings = 1 << 20

// AgentSignedIn reports whether the home agent's tasks share holds a sign-in:
// Claude Code's own, or settings that stand in for one. ok is false for an
// agent of which that cannot be told. For an added Claude account only the
// sign-in in its own folder there counts: on the home's own, its tasks would
// run on another account.
func AgentSignedIn(dataDir, agent, account string) (signedIn, ok bool) {
	home := AgentDir(dataDir, agent)
	if agent != "claude" || home == "" {
		return false, false
	}
	Confine(dataDir)
	config := filepath.Join(home, ".claude")
	if own := claudeAccountDir(home, account); own != "" {
		config = own
	}
	info, err := homefs.Stat(filepath.Join(config, ".credentials.json"))
	if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return true, true
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// Claude Code says itself what is wrong with a file it cannot read.
		return true, true
	}
	path := filepath.Join(config, "settings.json")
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

// claudeAccountDir is the folder of an added Claude account in home, "" for
// the default account.
func claudeAccountDir(home, account string) string {
	if !taskIDRE.MatchString(account) || account == "default" {
		return ""
	}
	return filepath.Join(home, ClaudeAccountsName, account)
}

// MakeClaudeAccount makes the folder an added Claude account signs in to in
// home, which Claude Code gets as CLAUDE_CONFIG_DIR. Its conversations stay
// with the home's other ones: projects is a link to them.
func MakeClaudeAccount(home, account string) (string, error) {
	dir := claudeAccountDir(home, account)
	if dir == "" {
		return "", fmt.Errorf("Claude account %q cannot name a folder", account)
	}
	// Tasks write in this home: a link they left there must not lead out.
	r, err := os.OpenRoot(home)
	if err != nil {
		return "", err
	}
	defer r.Close()
	rel := filepath.Join(ClaudeAccountsName, account)
	for _, d := range []string{rel, filepath.Join(".claude", "projects")} {
		if err := r.MkdirAll(d, 0o700); err != nil {
			return "", err
		}
	}
	projects := filepath.Join(rel, "projects")
	if _, err := r.Lstat(projects); errors.Is(err, fs.ErrNotExist) {
		err = r.Symlink(filepath.Join("..", "..", ".claude", "projects"), projects)
		if err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	return dir, nil
}
