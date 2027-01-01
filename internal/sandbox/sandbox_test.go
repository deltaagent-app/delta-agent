package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

func recipe(workspace string) *model.SandboxRecipe {
	rule := func(now string) model.SandboxRule { return model.SandboxRule{Want: now, Now: now} }
	commits := model.SandboxAnyBranch
	if workspace == model.SandboxRead {
		commits = model.SandboxNone
	}
	return &model.SandboxRecipe{
		Version: model.SandboxRecipeVersion, Mode: model.PermissionAsk,
		Mounts: []model.SandboxMount{
			{Part: model.SandboxWorkspace, Access: workspace}, {Part: model.SandboxGit, Access: workspace},
			{Part: model.SandboxArtifacts, Access: model.SandboxWrite},
			{Part: model.SandboxTemp, Access: model.SandboxWrite}, {Part: model.SandboxHome, Access: model.SandboxWrite},
		},
		Hosts:   model.SandboxHosts{Model: []string{"api.example.com"}, List: []string{"*.example.org"}, Other: rule(model.SandboxRefuse)},
		Commits: rule(commits), Push: rule(model.SandboxAgent), API: rule(model.SandboxTask),
		AskSecrets: rule(model.SandboxAsk), Tools: rule(model.SandboxAgent),
	}
}

// What a container cannot carry out fails the start instead of being left out.
func TestCheckRefusesWhatItCannotCarryOut(t *testing.T) {
	for _, access := range []string{model.SandboxRead, model.SandboxWrite} {
		if err := Check(recipe(access)); err != nil {
			t.Fatalf("%s: %v", access, err)
		}
	}
	own := recipe(model.SandboxWrite)
	own.Mounts = append(own.Mounts, model.SandboxMount{Part: model.SandboxSignInFolder, Access: model.SandboxWrite, Shared: model.SandboxSharedAgent},
		model.SandboxMount{Part: model.SandboxPersonal, Access: model.SandboxRead})
	if err := Check(own); err != nil {
		t.Fatalf("a home of the task's own with what goes beside it: %v", err)
	}
	for name, change := range map[string]func(*model.SandboxRecipe){
		"version":                 func(r *model.SandboxRecipe) { r.Version++ },
		"mode":                    func(r *model.SandboxRecipe) { r.Mode = model.PermissionCLI },
		"unknown part":            func(r *model.SandboxRecipe) { r.Mounts[0].Part = "cellar" },
		"unknown access":          func(r *model.SandboxRecipe) { r.Mounts[0].Access = "maybe" },
		"part twice":              func(r *model.SandboxRecipe) { r.Mounts = append(r.Mounts, r.Mounts[0]) },
		"no workspace":            func(r *model.SandboxRecipe) { r.Mounts = r.Mounts[1:] },
		"git apart":               func(r *model.SandboxRecipe) { r.Mounts[1].Access = model.SandboxRead },
		"read-only home":          func(r *model.SandboxRecipe) { r.Mounts[4].Access = model.SandboxRead },
		"read-only artifacts":     func(r *model.SandboxRecipe) { r.Mounts[2].Access = model.SandboxRead },
		"asks for a host":         func(r *model.SandboxRecipe) { r.Hosts.Other.Now = model.SandboxAsk },
		"own branch":              func(r *model.SandboxRecipe) { r.Commits.Now = model.SandboxOwnBranch },
		"commits without writing": func(r *model.SandboxRecipe) { r.Commits.Now = model.SandboxNone },
		"push that asks":          func(r *model.SandboxRecipe) { r.Push.Now = model.SandboxAsk },
		"tools held":              func(r *model.SandboxRecipe) { r.Tools.Now = model.SandboxAllowed },
		"secrets refused":         func(r *model.SandboxRecipe) { r.AskSecrets.Now = model.SandboxRefuse },
		"api unknown":             func(r *model.SandboxRecipe) { r.API.Now = "" },
		"sign-in in a shared home": func(r *model.SandboxRecipe) {
			r.Mounts[4].Shared = model.SandboxSharedTasks
			r.Mounts = append(r.Mounts, model.SandboxMount{Part: model.SandboxSignInFolder, Access: model.SandboxRead, Shared: model.SandboxSharedAgent})
		},
		"personal files in a shared home": func(r *model.SandboxRecipe) {
			r.Mounts[4].Shared = model.SandboxSharedTasks
			r.Mounts = append(r.Mounts, model.SandboxMount{Part: model.SandboxPersonal, Access: model.SandboxRead})
		},
		"writable personal files": func(r *model.SandboxRecipe) {
			r.Mounts = append(r.Mounts, model.SandboxMount{Part: model.SandboxPersonal, Access: model.SandboxWrite})
		},
		"host not a host": func(r *model.SandboxRecipe) { r.Hosts.List = []string{"http://x/y"} },
	} {
		r := recipe(model.SandboxWrite)
		change(r)
		if Check(r) == nil {
			t.Errorf("%s: accepted", name)
		}
		if _, err := Policy(r); err == nil {
			t.Errorf("%s: has a policy", name)
		}
		if _, err := Mounts(r, nil, t.TempDir()); err == nil {
			t.Errorf("%s: has mounts", name)
		}
	}
	if Check(nil) == nil || Check(&model.SandboxRecipe{}) == nil {
		t.Error("an absent or unreadable recipe was accepted")
	}
}

func TestPolicyFollowsTheHosts(t *testing.T) {
	r := recipe(model.SandboxWrite)
	p, err := Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"api.example.com": true, "a.example.org": true, "example.net": false} {
		if got := p.Allows(host, 443); got != want {
			t.Errorf("%s allowed = %v, want %v", host, got, want)
		}
	}
	if p.Refusal == "" {
		t.Error("a refusal names the server's allowlist")
	}
	r.Hosts.Other.Now = model.SandboxAnyHost
	if p, err = Policy(r); err != nil || !p.Allows("example.net", 8443) {
		t.Errorf("any host: %v", err)
	}
}

func TestMounts(t *testing.T) {
	cwd := t.TempDir()
	tree := []container.Mount{{Source: cwd}, {Source: filepath.Join(cwd, ".git", "hooks"), ReadOnly: true}}
	got, err := Mounts(recipe(model.SandboxWrite), tree, cwd)
	if err != nil || len(got) != 2 || got[0].ReadOnly {
		t.Fatalf("writable: %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(cwd, artifacts.WorkDir)); !os.IsNotExist(err) {
		t.Errorf("a writable workspace got an artifact folder: %v", err)
	}

	got, err = Mounts(recipe(model.SandboxRead), tree, cwd)
	if err != nil || len(got) != 3 {
		t.Fatalf("read-only: %+v, %v", got, err)
	}
	work := filepath.Join(cwd, artifacts.WorkDir)
	if !got[0].ReadOnly || !got[1].ReadOnly || got[2].ReadOnly || got[2].Source != work {
		t.Errorf("read-only mounts = %+v", got)
	}
	if tree[0].ReadOnly {
		t.Error("the caller's mounts were changed")
	}
	if info, err := os.Stat(work); err != nil || !info.IsDir() {
		t.Errorf("artifact folder: %v", err)
	}

	question := recipe(model.SandboxRead)
	question.Mounts = append(question.Mounts[:2:2], question.Mounts[3:]...)
	if got, err = Mounts(question, tree, t.TempDir()); err != nil || len(got) != 2 {
		t.Errorf("without an artifact folder: %+v, %v", got, err)
	}

	linked := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, artifacts.WorkDir)); err != nil {
		t.Skip("no symbolic links here")
	}
	if _, err = Mounts(recipe(model.SandboxRead), tree, linked); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a linked artifact folder: %v", err)
	}
}
