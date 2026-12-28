package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPlanUninstallListsWorktreesAndBranches(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	inside, err := m.Create(ctx, repo, "tsk_inside", "Inside")
	if err != nil {
		t.Fatalf("Create inside: %v", err)
	}
	outsideRoot := t.TempDir()
	outsideM := New(outsideRoot)
	outside, err := outsideM.Create(ctx, repo, "tsk_outside", "Outside")
	if err != nil {
		t.Fatalf("Create outside: %v", err)
	}
	runGit(t, repo, "branch", "standalone-abc234")
	runGit(t, repo, "branch", "feature/keep")
	// A second project path for the same repository is deduplicated.
	plan, err := PlanUninstall(ctx, []string{repo, inside.Path}, []string{"tsk_01aaaaabc234"}, root)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if len(plan.Repos) != 1 {
		t.Fatalf("repos = %d, want 1: %+v", len(plan.Repos), plan.Repos)
	}
	r := plan.Repos[0]
	if pathIdentity(r.Root) != pathIdentity(repo) {
		t.Fatalf("root = %q, want %q", r.Root, repo)
	}
	if len(r.Worktrees) != 1 || pathIdentity(r.Worktrees[0].Path) != pathIdentity(inside.Path) {
		t.Fatalf("worktrees = %+v, want only %s", r.Worktrees, inside.Path)
	}
	if r.Worktrees[0].Branch != inside.Branch || r.Worktrees[0].Missing || r.Worktrees[0].Locked {
		t.Fatalf("worktree = %+v", r.Worktrees[0])
	}
	if !slices.Contains(r.Branches, inside.Branch) || !slices.Contains(r.Branches, "standalone-abc234") {
		t.Fatalf("branches = %v, want inside %q and standalone", r.Branches, inside.Branch)
	}
	if slices.Contains(r.Branches, outside.Branch) {
		t.Fatalf("branches = %v, must keep branch checked out outside root %q", r.Branches, outside.Branch)
	}
	if slices.Contains(r.Branches, "feature/keep") {
		t.Fatalf("branches = %v, must keep a branch Delta Agent did not make", r.Branches)
	}
	if plan.Empty() {
		t.Fatal("plan.Empty() = true for non-empty plan")
	}
}

func TestApplyUninstallRemovesWorktreesAndBranchesIdempotently(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	dirty, err := m.Create(ctx, repo, "tsk_dirty", "Dirty")
	if err != nil {
		t.Fatalf("Create dirty: %v", err)
	}
	writeFile(t, filepath.Join(dirty.Path, "uncommitted.txt"), "keep me?\n")
	clean, err := m.Create(ctx, repo, "tsk_clean", "Clean")
	if err != nil {
		t.Fatalf("Create clean: %v", err)
	}
	outside, err := New(t.TempDir()).Create(ctx, repo, "tsk_outside", "Outside")
	if err != nil {
		t.Fatalf("Create outside: %v", err)
	}
	runGit(t, repo, "branch", "orphan-abc234")

	plan, err := PlanUninstall(ctx, []string{repo}, []string{"tsk_01aaaaabc234"}, root)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if err := ApplyUninstall(ctx, plan); err != nil {
		t.Fatalf("ApplyUninstall: %v", err)
	}
	for _, p := range []string{dirty.Path, clean.Path} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists after apply (err %v)", p, err)
		}
	}
	if _, err := os.Stat(outside.Path); err != nil {
		t.Errorf("outside worktree %s removed: %v", outside.Path, err)
	}
	checkouts, err := Checkouts(ctx, repo)
	if err != nil {
		t.Fatalf("Checkouts: %v", err)
	}
	for _, c := range checkouts {
		if c.Path == dirty.Path || c.Path == clean.Path {
			t.Errorf("worktree %s still registered", c.Path)
		}
		if c.Path == outside.Path && c.Branch != outside.Branch {
			t.Errorf("outside worktree = %+v, want branch %s", c, outside.Branch)
		}
	}
	out := runGit(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	branches := strings.Fields(out)
	for _, gone := range []string{dirty.Branch, clean.Branch, "orphan-abc234"} {
		if slices.Contains(branches, gone) {
			t.Errorf("branch %s still exists; branches = %v", gone, branches)
		}
	}
	for _, kept := range []string{"main", outside.Branch} {
		if !slices.Contains(branches, kept) {
			t.Errorf("branch %s removed; branches = %v", kept, branches)
		}
	}
	// Applying the same plan again is a no-op.
	if err := ApplyUninstall(ctx, plan); err != nil {
		t.Fatalf("second ApplyUninstall: %v", err)
	}
	// A fresh plan is empty.
	again, err := PlanUninstall(ctx, []string{repo}, nil, root)
	if err != nil {
		t.Fatalf("second PlanUninstall: %v", err)
	}
	if !again.Empty() {
		t.Fatalf("second plan not empty: %+v", again)
	}
}

func TestApplyUninstallHandlesLockedAndMissingWorktrees(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	locked, err := m.Create(ctx, repo, "tsk_locked", "Locked")
	if err != nil {
		t.Fatalf("Create locked: %v", err)
	}
	runGit(t, repo, "worktree", "lock", locked.Path)
	missing, err := m.Create(ctx, repo, "tsk_missing", "Missing")
	if err != nil {
		t.Fatalf("Create missing: %v", err)
	}
	// Make it prunable: the directory disappears while the registration stays.
	if err := os.RemoveAll(missing.Path); err != nil {
		t.Fatal(err)
	}
	missingLocked, err := m.Create(ctx, repo, "tsk_missing_locked", "Missing Locked")
	if err != nil {
		t.Fatalf("Create missing locked: %v", err)
	}
	runGit(t, repo, "worktree", "lock", missingLocked.Path)
	if err := os.RemoveAll(missingLocked.Path); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanUninstall(ctx, []string{repo}, nil, root)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if len(plan.Repos) != 1 {
		t.Fatalf("repos = %+v", plan.Repos)
	}
	byPath := map[string]UninstallWorktree{}
	for _, wt := range plan.Repos[0].Worktrees {
		byPath[pathIdentity(wt.Path)] = wt
	}
	if wt := byPath[pathIdentity(locked.Path)]; !wt.Locked || wt.Missing {
		t.Errorf("locked worktree = %+v, want Locked true Missing false", wt)
	}
	if wt := byPath[pathIdentity(missing.Path)]; wt.Locked || !wt.Missing {
		t.Errorf("missing worktree = %+v, want Locked false Missing true", wt)
	}
	if wt := byPath[pathIdentity(missingLocked.Path)]; !wt.Locked || !wt.Missing {
		t.Errorf("missing locked worktree = %+v, want Locked true Missing true", wt)
	}
	if err := ApplyUninstall(ctx, plan); err != nil {
		t.Fatalf("ApplyUninstall: %v", err)
	}
	registrations, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatalf("listWorktreeRegistrations: %v", err)
	}
	if len(registrations) != 1 || pathIdentity(registrations[0].Path) != pathIdentity(repo) {
		t.Fatalf("registrations after apply = %+v, want only main", registrations)
	}
	// Missing paths are unregistered; their directories are gone.
	for _, p := range []string{locked.Path, missing.Path, missingLocked.Path} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after apply (err %v)", p, err)
		}
	}
	if err := ApplyUninstall(ctx, plan); err != nil {
		t.Fatalf("second ApplyUninstall: %v", err)
	}
}

func TestPlanUninstallSkipsMainOutsideAndMissingPaths(t *testing.T) {
	ctx := context.Background()
	// Use the repo root as both worktree root and main checkout: the main
	// checkout is not below worktreeRoot, and even a worktree directly at
	// root would be skipped.
	repo := newTestRepo(t)
	root := filepath.Dir(repo)
	// A sibling repo outside the given worktree root is not touched.
	other := newTestRepo(t)
	otherWT, err := New(root).Create(ctx, other, "tsk_other", "Other")
	if err != nil {
		t.Fatalf("Create other: %v", err)
	}
	plan, err := PlanUninstall(ctx, []string{
		repo,
		other,
		filepath.Join(t.TempDir(), "missing-repo"),
		t.TempDir(), // not a git repository
	}, nil, filepath.Join(root, "no-worktrees-here"))
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if !plan.Empty() {
		t.Fatalf("plan = %+v, want empty (worktree root does not contain %s)", plan, otherWT.Path)
	}
	// A canceled context is an error, not a skipped project.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := PlanUninstall(canceled, []string{repo}, nil, root); err == nil {
		t.Fatal("PlanUninstall with canceled context succeeded, want error")
	}
}

func TestPlanUninstallOnlyWorktreesStrictlyUnderRoot(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	created, err := m.Create(ctx, repo, "tsk_one", "One")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	plan, err := PlanUninstall(ctx, []string{repo}, nil, root)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if len(plan.Repos) != 1 || len(plan.Repos[0].Worktrees) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	// The worktree root itself is not a registered worktree, but a path
	// equal to it is never reported as strictly within.
	if strictlyWithin(created.Path, created.Path) {
		t.Fatalf("strictlyWithin(%q, itself) = true", created.Path)
	}
}

func TestPlanUninstallKeepsTaskBranchCheckedOutInMain(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	runGit(t, repo, "checkout", "-b", "main-checked-abc234")
	root := t.TempDir()
	wt, err := New(root).Create(ctx, repo, "tsk_wt", "Worktree")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	plan, err := PlanUninstall(ctx, []string{repo}, []string{"tsk_01aaaaabc234"}, root)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if len(plan.Repos) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	if slices.Contains(plan.Repos[0].Branches, "main-checked-abc234") {
		t.Fatalf("branches = %v, must keep branch checked out in the main checkout", plan.Repos[0].Branches)
	}
	if !slices.Contains(plan.Repos[0].Branches, wt.Branch) {
		t.Fatalf("branches = %v, want worktree branch %q", plan.Repos[0].Branches, wt.Branch)
	}
	if err := ApplyUninstall(ctx, plan); err != nil {
		t.Fatalf("ApplyUninstall: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, repo, "branch", "--show-current")); got != "main-checked-abc234" {
		t.Fatalf("main checkout branch = %q, want main-checked-abc234", got)
	}
}

func TestPlanUninstallFindsRetainedTaskBranches(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	const known = "tsk_01aaaaabc234"
	for _, branch := range []string{
		branchName("Fix the login", known),
		// Not provably a known task's: kept.
		"fix-the-login-zzz999", "delta-agent/old-work-zzz999", "feature/fix-abc234", "Fix-abc234", "abc234", "release-task",
	} {
		runGit(t, repo, "branch", branch)
	}
	plan, err := PlanUninstall(ctx, []string{repo}, []string{known, "___"}, t.TempDir())
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if len(plan.Repos) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	want := []string{"fix-the-login-abc234"}
	if got := plan.Repos[0].Branches; !slices.Equal(got, want) {
		t.Fatalf("branches = %v, want %v", got, want)
	}
}
