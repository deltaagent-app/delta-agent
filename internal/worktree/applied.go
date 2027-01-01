package worktree

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/gitguard"
)

const (
	// patchMaxAhead and patchMaxBehind cap the commits a patch comparison
	// reads on the branch and on the base since they forked. A branch further
	// from its base is judged by ancestry only.
	patchMaxAhead  = 200
	patchMaxBehind = 2000
	// patchBudget bounds the patch comparisons of one listing or one branch
	// deletion. Branches still unchecked when it runs out are judged by
	// ancestry only.
	patchBudget = 10 * time.Second
	// patchIDMinMinor is the first git 2.x whose patch-id hashes binary
	// content and mode changes. Older versions skip both, so two different
	// binary changes to one file read as the same patch; there only the tree
	// comparison runs.
	patchIDMinMinor = 39
)

// patchIndex finds branches whose commits are not all on the base while their
// changes are: a squash merge, a rebase merge or cherry-picks, as a GitHub,
// GitLab or Azure DevOps merge leaves them. A branch counts as applied when, among the base's
// commits since the fork point,
//
//   - one has the branch tip's tree, or
//   - one carries the branch's whole change (merge base to tip) as one patch,
//     compared by git patch-id, or
//   - every commit the base lacks is a non-merge commit whose patch one of
//     them carries.
//
// It only reads the repository. Patch ids are cached per commit, so the base
// commits that several branches share are diffed once.
type patchIndex struct {
	root, baseHead string
	deadline       time.Time
	// patches is false when git's patch-id cannot be trusted (see
	// patchIDMinMinor); the tree comparison still runs.
	patches bool
	ids     map[string]string     // commit → patch id, "" when it changes nothing
	ranges  map[string]*baseRange // merge base → the base's commits since it
}

// baseRange is the base's commits since one fork point.
type baseRange struct {
	trees   map[string]bool
	commits []string        // the non-merge ones
	patches map[string]bool // their patch ids, nil until read
}

func newPatchIndex(root, baseHead string) *patchIndex {
	return &patchIndex{
		root: root, baseHead: baseHead, deadline: time.Now().Add(patchBudget),
		patches: patchIDsTrusted(),
		ids:     map[string]string{}, ranges: map[string]*baseRange{},
	}
}

// applied reports whether the base has the changes of head, a commit ahead
// commits in front of the base and behind commits behind it. A failure, a
// spent budget or a branch too far from the base reads as not applied, so a
// branch is never called merged on a guess.
func (p *patchIndex) applied(ctx context.Context, head string, ahead, behind int) bool {
	// With nothing new on the base since the fork, nothing there can carry
	// the branch's changes.
	if p == nil || head == "" || ahead <= 0 || behind <= 0 || ahead > patchMaxAhead || behind > patchMaxBehind {
		return false
	}
	if !time.Now().Before(p.deadline) {
		return false
	}
	ctx, cancel := context.WithDeadline(ctx, p.deadline)
	defer cancel()
	out, err := git(ctx, p.root, "merge-base", p.baseHead, head)
	if err != nil {
		return false
	}
	mergeBase := strings.TrimSpace(out)
	if mergeBase == "" {
		return false
	}
	since, err := p.baseSince(ctx, mergeBase)
	if err != nil {
		return false
	}
	if tree, err := git(ctx, p.root, "rev-parse", "--verify", "--quiet", head+"^{tree}"); err == nil &&
		since.trees[strings.TrimSpace(tree)] {
		return true
	}
	if !p.patches {
		return false
	}
	carried, err := p.basePatches(ctx, since)
	if err != nil || len(carried) == 0 {
		return false
	}
	// A squash merge: the base has the whole change as one commit.
	if id, err := p.rangePatchID(ctx, mergeBase, head); err == nil && id != "" && carried[id] {
		return true
	}
	// One commit ahead: its patch was the whole change just compared.
	if ahead == 1 {
		return false
	}
	// A rebase merge or cherry-picks: the base has every commit's patch.
	out, err = git(ctx, p.root, "rev-list", "--parents", "--max-count="+strconv.Itoa(patchMaxAhead+1),
		head, "^"+p.baseHead)
	if err != nil {
		return false
	}
	commits := []string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			// A merge commit (or a root commit) has no single patch to compare.
			return false
		}
		commits = append(commits, fields[0])
	}
	if len(commits) != ahead {
		return false
	}
	if err := p.readPatchIDs(ctx, commits); err != nil {
		return false
	}
	for _, c := range commits {
		if id := p.ids[c]; id == "" || !carried[id] {
			return false
		}
	}
	return true
}

// baseSince lists the base's commits since mergeBase: every tree, and the
// non-merge commits whose patches the comparison reads.
func (p *patchIndex) baseSince(ctx context.Context, mergeBase string) (*baseRange, error) {
	if r, ok := p.ranges[mergeBase]; ok {
		return r, nil
	}
	out, err := git(ctx, p.root, "rev-list", "--format=%H %T %P",
		"--max-count="+strconv.Itoa(patchMaxBehind), p.baseHead, "^"+mergeBase)
	if err != nil {
		return nil, err
	}
	r := &baseRange{trees: map[string]bool{}}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		// rev-list prints a "commit <id>" header before each formatted line.
		if len(fields) < 2 || fields[0] == "commit" {
			continue
		}
		r.trees[fields[1]] = true
		if len(fields) == 3 {
			r.commits = append(r.commits, fields[0])
		}
	}
	p.ranges[mergeBase] = r
	return r, nil
}

// basePatches is the set of patch ids the base's commits since a fork carry.
func (p *patchIndex) basePatches(ctx context.Context, r *baseRange) (map[string]bool, error) {
	if r.patches != nil {
		return r.patches, nil
	}
	if err := p.readPatchIDs(ctx, r.commits); err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(r.commits))
	for _, c := range r.commits {
		if id := p.ids[c]; id != "" {
			set[id] = true
		}
	}
	r.patches = set
	return set, nil
}

// patchDiffArgs are the diff options every patch id is computed with, so the
// two sides of a comparison always match: full blob ids and no rename
// detection, whatever the user's configuration says.
var patchDiffArgs = []string{"diff-tree", "-p", "--full-index", "--no-renames", "--no-color", "--no-ext-diff"}

// readPatchIDs computes the patch id of each commit not cached yet with one
// diff-tree | patch-id pipeline. A commit that changes nothing gets "".
func (p *patchIndex) readPatchIDs(ctx context.Context, commits []string) error {
	todo := []string{}
	for _, c := range commits {
		if _, ok := p.ids[c]; !ok {
			todo = append(todo, c)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	args := append(append([]string{}, patchDiffArgs...), "--root", "--stdin")
	out, err := gitPipe(ctx, p.root, strings.Join(todo, "\n")+"\n", args, []string{"patch-id", "--stable"})
	if err != nil {
		return err
	}
	read := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 {
			read[fields[1]] = fields[0]
		}
	}
	for _, c := range todo {
		p.ids[c] = read[c]
	}
	return nil
}

// rangePatchID is the patch id of the whole change from one commit to
// another, "" when they have the same tree.
func (p *patchIndex) rangePatchID(ctx context.Context, from, to string) (string, error) {
	args := append(append([]string{}, patchDiffArgs...), from, to)
	out, err := gitPipe(ctx, p.root, "", args, []string{"patch-id", "--stable"})
	if err != nil {
		return "", err
	}
	if fields := strings.Fields(out); len(fields) > 0 {
		return fields[0], nil
	}
	return "", nil
}

// gitPipe runs git first, with input on its stdin, piped into git second, both
// in dir, and returns what second prints. Nothing is buffered in between, so
// a long diff streams straight into patch-id.
func gitPipe(ctx context.Context, dir, input string, first, second []string) (string, error) {
	fullA := append([]string{"-C", dir}, first...)
	fullB := append([]string{"-C", dir}, second...)
	a, err := gitguard.Command(ctx, dir, first...)
	if err != nil {
		return "", err
	}
	b, err := gitguard.Command(ctx, dir, second...)
	if err != nil {
		return "", err
	}
	childproc.Bound(a)
	childproc.Bound(b)
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	var stdout, stderrA, stderrB bytes.Buffer
	a.Stdin = strings.NewReader(input)
	a.Stdout, a.Stderr = w, &stderrA
	b.Stdin = r
	b.Stdout, b.Stderr = &stdout, &stderrB
	if err := b.Start(); err != nil {
		r.Close()
		w.Close()
		return "", &CommandError{Args: fullB, Err: err}
	}
	r.Close()
	startErr := a.Start()
	// Only a holds the write end now, so b sees EOF when a exits (or at once
	// when a never started).
	w.Close()
	var waitA error
	if startErr == nil {
		waitA = childproc.Settle(a.Wait())
	}
	waitB := childproc.Settle(b.Wait())
	switch {
	case startErr != nil:
		return "", &CommandError{Args: fullA, Err: startErr}
	case waitB != nil:
		return "", &CommandError{Args: fullB, Err: waitB, Stderr: stderrB.String()}
	case waitA != nil:
		return "", &CommandError{Args: fullA, Err: waitA, Stderr: stderrA.String()}
	}
	return stdout.String(), nil
}

var patchIDVersion struct {
	once    sync.Once
	trusted bool
}

// patchIDsTrusted reports whether the git on PATH computes patch ids that see
// binary content and mode changes (2.39 and later). It asks once per process.
func patchIDsTrusted() bool {
	patchIDVersion.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "git", "version").Output()
		if err == nil {
			patchIDVersion.trusted = gitVersionAtLeast(string(out), 2, patchIDMinMinor)
		}
	})
	return patchIDVersion.trusted
}

// gitVersionAtLeast parses `git version` output such as "git version 2.39.3
// (Apple Git-146)" or "git version 2.45.1.windows.1".
func gitVersionAtLeast(out string, major, minor int) bool {
	fields := strings.Fields(out)
	if len(fields) < 3 {
		return false
	}
	parts := strings.Split(fields[2], ".")
	if len(parts) < 2 {
		return false
	}
	gotMajor, err1 := strconv.Atoi(parts[0])
	gotMinor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	return gotMajor > major || (gotMajor == major && gotMinor >= minor)
}
