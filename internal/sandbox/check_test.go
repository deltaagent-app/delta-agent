package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
)

// A Git folder that is mounted already is not mounted again: an engine refuses
// two mounts at one place.
func TestReadOnlyGitMountsItOnce(t *testing.T) {
	cwd := t.TempDir()
	git := filepath.Join(cwd, ".git")
	if err := os.Mkdir(git, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, tree := range map[string][]container.Mount{
		"not mounted":     {{Source: cwd}},
		"at its own path": {{Source: cwd}, {Source: git}},
		"the task's own":  {{Source: cwd}, {Source: "/elsewhere/git", Target: git}},
	} {
		n := 0
		for _, m := range ReadOnlyGit(tree, cwd) {
			if m.Source == git || m.Target == git {
				n++
				if !m.ReadOnly {
					t.Errorf("%s: writable %+v", name, m)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s: %d mounts of the Git folder", name, n)
		}
	}
}

// Only the mode that asks has hosts a person opened; a check never has more.
func TestCheckPolicy(t *testing.T) {
	opened := []egress.Opened{{Host: "opened.test", Port: 443}}
	asks := func(other string) *model.SandboxRecipe {
		r := recipe(model.SandboxWrite)
		r.Hosts.List, r.Hosts.Other = []string{"listed.test"}, model.SandboxRule{Want: other, Now: other}
		return r
	}
	for other, want := range map[string]bool{model.SandboxAsk: true, model.SandboxRefuse: false} {
		p, err := CheckPolicy(asks(other), opened)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Allows("opened.test", 443); got != want || !p.Allows("listed.test", 443) || p.Allows("other.test", 443) {
			t.Errorf("%s: opened %v, want %v", other, got, want)
		}
	}
	direct := asks(model.SandboxAnyHost)
	direct.Mode, direct.Network = model.PermissionFull, model.SandboxDirect
	if p, err := CheckPolicy(direct, nil); p != nil || err != nil {
		t.Errorf("direct: %v, %v", p, err)
	}
}
