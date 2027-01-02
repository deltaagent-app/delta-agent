package taskhome

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A fresh home skips Antigravity CLI's first screens; what the agent stored
// there itself stays, and no other agent gets the file.
func TestFirstScreensPassedInTheHome(t *testing.T) {
	req := request(t, "agy", recipe(model.SandboxRead, false))
	write(t, filepath.Join(SignInDir(req.DataDir, "agy"), "antigravity-oauth-token"), "stand-in")
	path := filepath.Join(prepare(t, req).Dir, agyOnboarding)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var seen map[string]bool
	if err := json.Unmarshal(raw, &seen); err != nil || !seen["onboardingComplete"] || !seen["consumerOnboardingComplete"] {
		t.Errorf("first screens = %s, %v", raw, err)
	}

	write(t, path, "{}")
	prepare(t, req)
	if raw, _ := os.ReadFile(path); string(raw) != "{}" {
		t.Errorf("the agent's own file became %q", raw)
	}

	other := request(t, "claude", recipe("", false))
	if _, err := os.Stat(filepath.Join(prepare(t, other).Dir, agyOnboarding)); !os.IsNotExist(err) {
		t.Errorf("a file for another agent: %v", err)
	}
}
