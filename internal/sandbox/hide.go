package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/container"
)

// connectionsIn is where, in the home that tasks share, the MCP configuration
// of projects without the sandbox lies, tokens included
// (orchestrator.connectionsDirOn).
var connectionsIn = []string{".local", "state", "platform", "connections"}

// HideConnections covers those files for a run that shares the home: mounts
// that go right after the home itself. Each folder on the way is a mount of its
// own, so nobody in the sandbox can move one aside and have the next file
// written past the cover. empty is a folder of the caller's that is made, and
// stays, empty.
func HideConnections(home, empty string) ([]container.Mount, error) {
	if err := os.MkdirAll(empty, 0o700); err != nil {
		return nil, fmt.Errorf("hide the connections of other projects: %w", err)
	}
	if left, err := os.ReadDir(empty); err != nil || len(left) > 0 {
		return nil, fmt.Errorf("hide the connections of other projects: %s is not an empty folder", empty)
	}
	dir := filepath.Clean(home)
	out := make([]container.Mount, 0, len(connectionsIn))
	for _, part := range connectionsIn {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("hide the connections of other projects: %w", err)
		}
		// A link would have the cover land elsewhere.
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("hide the connections of other projects: %s is not a folder; remove it", dir)
		}
		out = append(out, container.Mount{Source: dir})
	}
	out[len(out)-1] = container.Mount{Source: empty, Target: dir, ReadOnly: true}
	return out, nil
}
