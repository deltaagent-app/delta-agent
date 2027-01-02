package taskhome

import (
	"errors"
	"io/fs"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/homefs"
)

// agyOnboarding is where Antigravity CLI stores that its first screens (the
// colours, then its terms with a box to share data) were seen, in a home.
const agyOnboarding = ".gemini/antigravity-cli/cache/onboarding.json"

// agyOnboarded marks them seen. The box on them is empty until somebody ticks
// it and its answer is not in this file, so this shares nothing.
const agyOnboarded = `{
  "consumerOnboardingComplete": true,
  "enterpriseOnboardingComplete": true,
  "onboardingComplete": true
}
`

// passFirstRun marks the first screens of agent as seen in a task's home. A
// home per task would show them for every task, and the task's brief, typed
// into them, would tick the box. Claude Code's are the caller's
// (seedClaudeOnboarding), and Codex has none.
func passFirstRun(home, agent string) error {
	if agent != "agy" {
		return nil
	}
	path := filepath.Join(home, filepath.FromSlash(agyOnboarding))
	if _, err := homefs.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
		// The task has started before.
		return nil
	}
	if err := ensureDir(home, filepath.Dir(filepath.FromSlash(agyOnboarding))); err != nil {
		return err
	}
	return homefs.WriteFile(path, []byte(agyOnboarded), 0o600)
}
