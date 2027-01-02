package gitguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What a person does with a commit that Take kept apart (Aside): put the
// task's branch on it, or drop it. Both work on the repository alone. The
// files of the workspace stay as they are, and the task's own Git folder
// follows at the next Offer.
//
// The refs are what counts, not the task's folder: they outlive it, so a
// commit can be settled after the task is done too.

var (
	// ErrKeptMoved means that the commit or the branch is no longer what the
	// person looked at. Nothing was changed.
	ErrKeptMoved = errors.New("the commits changed since you looked at them")
	// ErrKeptRefused means that the branch cannot be put on a kept commit.
	ErrKeptRefused = errors.New("the branch cannot be put on this commit")
)

// Why the branch cannot be put on a kept commit (Kept.Refused).
const (
	// KeptInUse: another folder has the branch checked out, whose files would
	// no longer fit.
	KeptInUse = "in_use"
	// KeptSwitched: the task has no branch, and its folder is on one by now.
	KeptSwitched = "switched"
	// KeptNoBranch: the branch is gone, or nobody knows which it was.
	KeptNoBranch = "no_branch"
)

const (
	// maxKept bounds the earlier kept commits of one task that are described.
	maxKept = 50
	// maxKeptLines bounds the commits named on one side of a comparison.
	maxKeptLines = 30
	// maxKeptText bounds the first line of a commit, and its author.
	maxKeptText = 200
)

// KeptQuery names the task whose kept commits are meant. The rest counts only
// when its Git folder is gone: the workspace, the repository for when that is
// gone too, and the short name of its branch.
type KeptQuery struct {
	Key    string `json:"key"`
	Dir    string `json:"dir,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Pushed are commits that went to the branch on a Git host without Git
	// noting it: Delta Agent pushes to an address, not to a remote.
	Pushed []string `json:"pushed,omitempty"`
}

// Kept is what is kept apart of a task, and the branch it is apart from.
type Kept struct {
	// Dir is where the host's git runs for the task.
	Dir string `json:"dir,omitempty"`
	// Branch is the task's branch, "" for a detached HEAD, and Tip its commit
	// in the repository.
	Branch string `json:"branch,omitempty"`
	Tip    string `json:"tip,omitempty"`
	// Refused is why the branch cannot be put on any of the commits, one of
	// the Kept words, and RefusedBy the folder that is in the way.
	Refused   string       `json:"refused,omitempty"`
	RefusedBy string       `json:"refused_by,omitempty"`
	Commits   []KeptCommit `json:"commits"`
}

// KeptCommit is a commit that is kept apart, compared with the task's branch.
type KeptCommit struct {
	Aside
	// Waiting means that nothing merges or publishes the task before a person
	// settled it. The others are of earlier: the agent went on without them.
	Waiting bool      `json:"waiting"`
	Subject string    `json:"subject"`
	Author  string    `json:"author,omitempty"`
	At      time.Time `json:"at"`
	// Gains are the newest commits the branch gets when it is put on this
	// one, and Loses those that are no longer on it then.
	Gains     []CommitLine `json:"gains"`
	GainCount int          `json:"gain_count"`
	Loses     []CommitLine `json:"loses"`
	LoseCount int          `json:"lose_count"`
	// PushRefused means that a Git host has commits of the branch, as far as
	// is known here, that are not in this one. A push, which is never forced,
	// is refused once the branch is here.
	PushRefused bool `json:"push_refused,omitempty"`
}

// CommitLine is one commit in a list.
type CommitLine struct {
	ID      string    `json:"id"`
	Subject string    `json:"subject"`
	Author  string    `json:"author,omitempty"`
	At      time.Time `json:"at"`
}

// KeptChoice is a person's choice about one kept commit. OnBranch and Tip are
// the branch and its commit as they saw them.
type KeptChoice struct {
	KeptQuery
	Commit string `json:"commit"`
	// Use puts the branch on the commit; without it the commit is dropped.
	Use      bool   `json:"use,omitempty"`
	OnBranch string `json:"on_branch,omitempty"`
	Tip      string `json:"tip,omitempty"`
}

// KeptCommits describes what is kept apart of a task, the commits that wait
// for a person first.
func (s *Store) KeptCommits(ctx context.Context, q KeptQuery) (*Kept, error) {
	if s == nil || !taskKeyRE.MatchString(q.Key) {
		return nil, fmt.Errorf("git guard: %q cannot name a Git folder", q.Key)
	}
	defer s.lockTask(q.Key)()
	st, _, err := s.keptState(q)
	if err != nil {
		return nil, err
	}
	return s.kept(ctx, st, q.Pushed)
}

// SettleKept carries out a person's choice, if the commit and the branch are
// still what they saw.
func (s *Store) SettleKept(ctx context.Context, c KeptChoice) error {
	if s == nil || !taskKeyRE.MatchString(c.Key) {
		return fmt.Errorf("git guard: %q cannot name a Git folder", c.Key)
	}
	if !commitRE.MatchString(c.Commit) {
		return fmt.Errorf("%w: %q is no commit", ErrKeptMoved, c.Commit)
	}
	defer s.lockTask(c.Key)()
	st, folder, err := s.keptState(c.KeptQuery)
	if err != nil {
		return err
	}
	dir, ref := st.dir(), keptRef(c.Key, c.Commit)
	if held, err := commitOf(ctx, dir, ref); err != nil {
		return err
	} else if held != c.Commit {
		return fmt.Errorf("%w: %s is no longer kept", ErrKeptMoved, c.Commit[:12])
	}
	if got := shortRef(st.Branch); got != c.OnBranch {
		return fmt.Errorf("%w: the task is on %s now", ErrKeptMoved, named(got))
	}
	tip, err := keptTip(ctx, st)
	if err != nil {
		return err
	}
	if tip != c.Tip {
		return fmt.Errorf("%w: %s got other commits", ErrKeptMoved, named(c.OnBranch))
	}
	if c.Use {
		refused, by, err := keptRefusal(ctx, st, tip)
		if err != nil {
			return err
		}
		if refused != "" {
			return fmt.Errorf("%w: %s", ErrKeptRefused, refusalText(refused, by, c.OnBranch))
		}
		// By compare-and-swap, so a commit made at this very moment stays.
		if err := moveBranch(ctx, st, tip, c.Commit); err != nil {
			if now, readErr := keptTip(ctx, st); readErr == nil && now != tip {
				return fmt.Errorf("%w: %s got other commits", ErrKeptMoved, named(c.OnBranch))
			}
			return err
		}
	}
	if folder {
		st.settled(c.Commit, c.Use)
		if err := s.writeTask(st); err != nil {
			return err
		}
	}
	if _, err := hostGit(ctx, dir, nil, "update-ref", "-d", ref, c.Commit); err != nil {
		return err
	}
	if !c.Use {
		return nil
	}
	// What the branch holds now is not apart from it any more.
	refs, err := keptRefsOf(ctx, dir, c.Key)
	if err != nil {
		return err
	}
	for _, a := range refs {
		in, err := isAncestor(ctx, dir, a.Commit, c.Commit)
		if err != nil {
			return err
		}
		if in {
			if _, err := hostGit(ctx, dir, nil, "update-ref", "-d", a.Ref, a.Commit); err != nil {
				return err
			}
		}
	}
	return nil
}

// keptState is the state of a task's folder, or as much of one as the kept
// commits of a task without a folder need.
func (s *Store) keptState(q KeptQuery) (st *taskState, folder bool, err error) {
	if s.HasTask(q.Key) {
		if st, err = s.readTask(q.Key); err != nil || st != nil {
			return st, st != nil, err
		}
	}
	for _, dir := range []string{q.Dir, q.Repo} {
		if dir == "" {
			continue
		}
		real, err := filepath.EvalSymlinks(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("git guard: %w", err)
		}
		r, err := discover(real)
		if err != nil {
			return nil, false, changed(dir, err.Error(), "")
		}
		if r == nil {
			continue
		}
		st = &taskState{Key: q.Key, Workspace: real, Top: r.top, GitDir: r.gitDir, Common: r.common}
		if q.Branch != "" {
			st.Branch = "refs/heads/" + q.Branch
		}
		return st, false, nil
	}
	return nil, false, fmt.Errorf("git guard: the repository of task %s: %w", q.Key, os.ErrNotExist)
}

// settled records a choice, for the folder to follow (rejoins). A commit that
// was dropped stays in Aside: the agent still has it, and it is not to be kept
// again.
func (st *taskState) settled(commit string, used bool) {
	i := slices.IndexFunc(st.Aside, func(a Aside) bool { return a.Commit == commit })
	if i < 0 {
		return
	}
	switch {
	case st.Aside[i].Reason == AsideElsewhere:
		st.Rejoin = commit
	case used:
		st.Given = commit // the agent's branch is on it
	}
	if used {
		st.Aside = slices.Delete(st.Aside, i, i+1)
	}
}

// rejoins reports whether the agent still has the commit checked out that it
// made beside its branch and that a person settled since. The folder then goes
// back to the task's branch; on the other one, every next commit would be kept
// apart again.
func (st *taskState) rejoins(refs *taskRefs) bool {
	return st.Rejoin != "" && !refs.onBranch && refs.head == st.Rejoin
}

func (s *Store) kept(ctx context.Context, st *taskState, pushed []string) (*Kept, error) {
	dir := st.dir()
	out := &Kept{Dir: dir, Branch: shortRef(st.Branch), Commits: []KeptCommit{}}
	refs, err := keptRefsOf(ctx, dir, st.Key)
	if err != nil || len(refs) == 0 {
		return out, err
	}
	if out.Tip, err = keptTip(ctx, st); err != nil {
		return nil, err
	}
	if out.Refused, out.RefusedBy, err = keptRefusal(ctx, st, out.Tip); err != nil {
		return nil, err
	}
	var hosts []string // what the Git hosts have of the branch
	if st.Branch != "" {
		text, err := hostGit(ctx, dir, nil, "for-each-ref", "--format=%(objectname)", "refs/remotes/*/"+out.Branch)
		if err != nil {
			return nil, err
		}
		hosts = strings.Fields(text)
	}
	for _, c := range pushed {
		if !commitRE.MatchString(c) || slices.Contains(hosts, c) {
			continue
		}
		if have, err := commitOf(ctx, dir, c); err != nil {
			return nil, err
		} else if have != "" {
			hosts = append(hosts, c)
		}
	}
	var earlier []KeptCommit
	for _, a := range refs {
		k := KeptCommit{Aside: a}
		if i := slices.IndexFunc(st.Aside, func(w Aside) bool { return w.Commit == a.Commit }); i >= 0 {
			k.Aside, k.Waiting = st.Aside[i], true
		} else if len(earlier) == maxKept {
			continue
		} else if in, err := isAncestor(ctx, dir, a.Commit, out.Tip); err != nil {
			return nil, err
		} else if in {
			continue // the branch has it
		}
		for _, c := range hosts {
			in, err := isAncestor(ctx, dir, c, a.Commit)
			if err != nil {
				return nil, err
			}
			k.PushRefused = k.PushRefused || !in
		}
		if err := compareKept(ctx, dir, &k, out.Tip); err != nil {
			return nil, err
		}
		if k.Waiting {
			out.Commits = append(out.Commits, k)
		} else {
			earlier = append(earlier, k)
		}
	}
	out.Commits = append(out.Commits, earlier...)
	return out, nil
}

// compareKept fills in k against the branch's commit tip, "" for a branch
// without commits.
func compareKept(ctx context.Context, dir string, k *KeptCommit, tip string) error {
	own, err := commitLines(ctx, dir, 1, k.Commit)
	if err != nil {
		return err
	}
	if len(own) == 1 {
		k.Subject, k.Author, k.At = own[0].Subject, own[0].Author, own[0].At
	}
	k.Loses = []CommitLine{}
	if k.GainCount, err = countNew(ctx, dir, tip, k.Commit); err != nil {
		return err
	}
	gains := []string{k.Commit}
	if tip != "" {
		gains = append(gains, "^"+tip)
		if k.LoseCount, err = countNew(ctx, dir, k.Commit, tip); err != nil {
			return err
		}
		if k.Loses, err = commitLines(ctx, dir, maxKeptLines, tip, "^"+k.Commit); err != nil {
			return err
		}
	}
	k.Gains, err = commitLines(ctx, dir, maxKeptLines, gains...)
	return err
}

// commitLines are the newest commits of revs, at most limit.
func commitLines(ctx context.Context, dir string, limit int, revs ...string) ([]CommitLine, error) {
	text, err := hostGit(ctx, dir, nil, append([]string{"log", "-z", "--no-show-signature", "--no-color", "--no-decorate",
		"--format=%H%x1f%ct%x1f%an%x1f%s", "--max-count=" + strconv.Itoa(limit)}, append(revs, "--")...)...)
	if err != nil {
		return nil, err
	}
	out := []CommitLine{}
	for _, line := range strings.Split(text, "\x00") {
		f := strings.SplitN(line, "\x1f", 4)
		if len(f) != 4 {
			continue
		}
		at, _ := strconv.ParseInt(f[1], 10, 64)
		out = append(out, CommitLine{ID: f[0], At: time.Unix(at, 0).UTC(), Author: clip(f[2]), Subject: clip(f[3])})
	}
	return out, nil
}

func clip(s string) string {
	if r := []rune(s); len(r) > maxKeptText {
		return string(r[:maxKeptText]) + "…"
	}
	return s
}

func keptRef(key, commit string) string { return keptRefs + key + "/" + commit[:12] }

// keptRefsOf are the refs that hold commits of a task, the newest first.
func keptRefsOf(ctx context.Context, dir, key string) ([]Aside, error) {
	text, err := hostGit(ctx, dir, nil, "for-each-ref", "--sort=-committerdate",
		"--format=%(objectname) %(refname)", keptRefs+key+"/")
	if err != nil {
		return nil, err
	}
	var out []Aside
	for _, line := range strings.Split(text, "\n") {
		// Only what keep wrote: a ref by another name is somebody's own.
		if commit, ref, ok := strings.Cut(line, " "); ok && commitRE.MatchString(commit) && ref == keptRef(key, commit) {
			out = append(out, Aside{Commit: commit, Ref: ref})
		}
	}
	return out, nil
}

// keptTip is the commit of the task's branch, "" when it has none.
func keptTip(ctx context.Context, st *taskState) (string, error) {
	return commitOf(ctx, st.dir(), st.tipRev())
}

// keptRefusal says why the task's branch, at tip, cannot be put on another
// commit, "" when it can.
func keptRefusal(ctx context.Context, st *taskState, tip string) (reason, by string, err error) {
	dir := st.dir()
	if st.Branch == "" {
		// Moving HEAD would take the folder off a branch a person chose.
		if dir != st.Workspace {
			return KeptNoBranch, "", nil
		}
		head, err := symbolicHead(ctx, dir)
		if err != nil || head != "" {
			return KeptSwitched, shortRef(head), err
		}
		return "", "", nil
	}
	if tip == "" {
		// Without a commit there is only a branch when it is checked out.
		if head, err := symbolicHead(ctx, dir); err != nil || head != st.Branch {
			return KeptNoBranch, "", err
		}
	}
	path, err := hostGit(ctx, dir, nil, "for-each-ref", "--format=%(worktreepath)", st.Branch)
	if err != nil || path == "" {
		return "", "", err
	}
	if dir == st.Workspace && realPath(path) == st.Top {
		return "", "", nil
	}
	// A worktree that was removed can still be listed.
	if _, err := os.Stat(path); err != nil {
		return "", "", nil
	}
	return KeptInUse, path, nil
}

func refusalText(reason, by, branch string) string {
	switch reason {
	case KeptInUse:
		return fmt.Sprintf("%s is checked out in %s, whose files would no longer fit", named(branch), by)
	case KeptSwitched:
		return fmt.Sprintf("the task had no branch checked out, and its folder is on %s now", by)
	}
	return "the branch of the task is gone"
}

func named(branch string) string {
	if branch == "" {
		return "no branch"
	}
	return branch
}
