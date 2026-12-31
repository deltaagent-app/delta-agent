package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
)

// addAgentInstallDirs puts the folders the agents' own installers use last on
// PATH. An agent installed while the server runs, as setup asks for, is then
// found without a restart. A separate agent user has agents of its own.
func addAgentInstallDirs(cfg config.Config) {
	home, err := os.UserHomeDir()
	if err != nil || cfg.AgentUser.Enabled() {
		return
	}
	dirs := filepath.SplitList(os.Getenv("PATH"))
	for _, dir := range agentcheck.InstallDirs(home) {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	_ = os.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator)))
}
