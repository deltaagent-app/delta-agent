package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SandboxConfig is for the sandbox of a project where bubblewrap carries it
// out: on Linux with [container] off.
type SandboxConfig struct {
	// ToolFolders are folders with tools every such sandbox also sees,
	// read-only. Their bin folder, or the folder itself without one, goes on
	// PATH.
	ToolFolders []string `toml:"tool_folders"`
}

// finalizeSandbox validates [sandbox]. A folder that is not there fails the
// start of a run and not the server's.
func finalizeSandbox(c *SandboxConfig) error {
	home, _ := os.UserHomeDir()
	folders := make([]string, 0, len(c.ToolFolders))
	for _, entry := range c.ToolFolders {
		f := strings.TrimSpace(entry)
		if f == "" {
			continue
		}
		if !filepath.IsAbs(f) && f != "~" && !strings.HasPrefix(f, "~/") {
			return fmt.Errorf("config: sandbox.tool_folders: %q is not an absolute path", entry)
		}
		f = Expand(f)
		if holdsPath(f, home) {
			return fmt.Errorf("config: sandbox.tool_folders: %q holds the whole home folder; name the folders with tools in it", entry)
		}
		if !slices.Contains(folders, f) {
			folders = append(folders, f)
		}
	}
	c.ToolFolders = folders
	return nil
}

// holdsPath reports whether path is dir or below it, also through links.
func holdsPath(dir, path string) bool {
	if path == "" {
		return false
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	rel, err := filepath.Rel(real(dir), real(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
