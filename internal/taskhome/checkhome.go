package taskhome

import (
	"fmt"
	"os"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/container"
)

// checksName is the folder beside a task's home with the home of its checks.
const checksName = "checks"

// CheckDir is the $HOME of the checks of a task whose run had a sandbox, ""
// for an id that cannot name one. It is kept as long as the task, so a check
// finds what an earlier one downloaded. It is never the agent's: the home that
// an agent's tasks share holds its sign-in, and an agent can leave one in a
// task's own home.
func CheckDir(dataDir, taskID string) string {
	home := Dir(dataDir, taskID)
	if home == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(home), checksName, homeName)
}

// MakeCheckHome makes the home of a task's checks, if it is not there.
func MakeCheckHome(dataDir, taskID string) (string, error) {
	home := CheckDir(dataDir, taskID)
	if home == "" {
		return "", fmt.Errorf("task id %q cannot name a home folder", taskID)
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		return "", fmt.Errorf("create the home of the task's checks: %w", err)
	}
	Confine(dataDir)
	return home, container.EnsureHome(home)
}
