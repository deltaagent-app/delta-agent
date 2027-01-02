package taskhome

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The hook that refuses Antigravity CLI's web search comes with a mode that
// has it off, in the place of whatever the agent left there, and goes with the
// next one; hooks of the agent's own stay then.
func TestSearchSwitchedOffInTheHome(t *testing.T) {
	req := request(t, "agy", recipe(model.SandboxRead, false))
	write(t, filepath.Join(SignInDir(req.DataDir, "agy"), "antigravity-oauth-token"), "stand-in")
	on, off := *req.Recipe, *req.Recipe
	off.WebSearch = &model.SandboxRule{Want: model.SandboxNone, Now: model.SandboxAgent}
	start := func(r model.SandboxRecipe) string {
		t.Helper()
		req.Recipe = &r
		raw, err := os.ReadFile(filepath.Join(prepare(t, req).Dir, agyHooks))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := start(on); got != "" {
		t.Errorf("a hook without the rule: %s", got)
	}
	var hooks map[string]map[string][]struct {
		Matcher string
		Hooks   []struct{ Type, Command string }
	}
	if err := json.Unmarshal([]byte(start(off)), &hooks); err != nil {
		t.Fatal(err)
	}
	h := hooks["delta-agent-web-search"]["PreToolUse"]
	if len(h) != 1 || h[0].Matcher != "search_web" || !strings.Contains(h[0].Hooks[0].Command, `"decision":"deny"`) {
		t.Errorf("hooks = %+v", hooks)
	}
	if got := start(on); got != "" {
		t.Errorf("the hook stays: %s", got)
	}

	// What the agent left: a file of its own, and a link out of the home.
	path := filepath.Join(Dir(req.DataDir, req.TaskID), agyHooks)
	write(t, path, "{}")
	if got := start(on); got != "{}" {
		t.Errorf("the agent's own hooks became %q", got)
	}
	outside := filepath.Join(t.TempDir(), "kept")
	write(t, outside, "x")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	symlink(t, outside, path)
	if got := start(off); got != agySearchOff {
		t.Errorf("over a link: %q", got)
	}
	if raw, _ := os.ReadFile(outside); string(raw) != "x" {
		t.Errorf("the file behind the link became %q", raw)
	}
}
