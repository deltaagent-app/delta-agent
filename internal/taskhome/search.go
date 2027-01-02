package taskhome

import (
	"errors"
	"io/fs"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/homefs"
)

// agyHooks is where Antigravity CLI reads a person's own hooks, in a home.
const agyHooks = ".gemini/config/hooks.json"

// agySearchOff refuses each call of Antigravity CLI's web search, which runs
// at its provider. Its deny rules do not reach that tool; a hook does, in
// subagents too (docs/notes/sandbox-clis.md).
const agySearchOff = `{
  "delta-agent-web-search": {
    "PreToolUse": [
      {
        "matcher": "search_web",
        "hooks": [
          {
            "type": "command",
            "command": "echo '{\"decision\":\"deny\",\"reason\":\"Web search is off in this permission mode. Go on without it.\"}'"
          }
        ]
      }
    ]
  }
}
`

// SearchOffInHome reports whether agent's web search is switched off with a
// file in its home.
func SearchOffInHome(agent string) bool { return agent == "agy" }

// setSearch switches the web search of agent off in a task's home, or back on
// after a start that had it off.
func setSearch(home, agent string, off bool) error {
	if !SearchOffInHome(agent) {
		return nil
	}
	path := filepath.Join(home, filepath.FromSlash(agyHooks))
	if !off {
		// Hooks the agent made itself stay.
		if raw, err := homefs.ReadFile(path); err != nil || string(raw) != agySearchOff {
			return nil
		}
		if err := homefs.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := ensureDir(home, filepath.Dir(filepath.FromSlash(agyHooks))); err != nil {
		return err
	}
	// Whatever is there goes first: the agent can have left a link or a folder.
	if err := homefs.RemoveAll(path); err != nil {
		return err
	}
	return homefs.WriteFile(path, []byte(agySearchOff), 0o600)
}
