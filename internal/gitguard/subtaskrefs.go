package gitguard

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// The branches of a task's subtasks in its own Git folder.
//
// The agent of a task that delegated work finds the branch x of a subtask as
// refs/remotes/x, so that `git diff x` and `git merge x` work. There it cannot
// clash with a branch: one the agent made, its own and the target are in
// refs/heads, and Git looks there first. Nothing under refs/remotes is ever
// taken back (readTaskRefs), so what the agent does to such a ref stays in its
// folder, until the next offer puts it right.

const (
	// MaxSubtaskBranches bounds the branches one folder is offered.
	MaxSubtaskBranches = 32

	subtaskRefs = "refs/remotes/"
	// subtaskHolds keep the offered commits, under a task's holdRefs.
	subtaskHolds = "subtasks/"
)

// OfferSubtasks gives a task's Git folder the newest commit of each of
// branches, which are its subtasks' and not checked here, and takes away those
// it offered before that are not among them or are gone. Of more than
// MaxSubtaskBranches it offers the first. left are those whose name the folder
// has for something of the agent's own. The agent must not be at work.
func (s *Store) OfferSubtasks(ctx context.Context, key string, branches []string) (left []string, err error) {
	if !s.HasTask(key) {
		return nil, nil
	}
	defer s.lockTask(key)()
	st, err := s.readTask(key)
	if err != nil || st == nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Join(s.taskDir(key), "git"))
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	defer root.Close()
	tips, err := branchTips(ctx, st.dir(), branches[:min(len(branches), MaxSubtaskBranches)])
	if err != nil {
		return nil, err
	}
	for branch := range tips {
		// The folder has these already.
		if ref := "refs/heads/" + branch; ref == st.Branch || ref == st.Target || subtaskRefs+branch == st.Target {
			delete(tips, branch)
		}
	}
	packed, err := readRooted(root, "packed-refs", maxPackedRefs)
	if err != nil {
		return nil, err
	}
	var gone []string
	for branch := range st.Subtasks {
		if _, still := tips[branch]; still || subtaskRefs+branch == st.Target {
			continue
		}
		if ours, err := offered(ctx, root, packed, st, branch, ""); err != nil {
			return nil, err
		} else if ours {
			gone = append(gone, branch)
		}
	}
	next := map[string]string{}
	for branch, tip := range tips {
		ours, err := offered(ctx, root, packed, st, branch, tip)
		if err != nil {
			return nil, err
		}
		if !ours {
			left = append(left, branch)
			if given := st.Subtasks[branch]; given != "" {
				next[branch] = given // it can be put right once the agent's work is elsewhere
			}
			continue
		}
		next[branch] = tip
	}
	// What is offered is held and noted first: a ref that was written and is
	// not in the state would count as the agent's.
	if err := s.holdSubtasks(ctx, st, next); err != nil {
		return nil, err
	}
	st.Subtasks = next
	if err := s.writeTask(st); err != nil {
		return nil, err
	}
	if err := dropRefs(root, packed, gone); err != nil {
		return nil, err
	}
	for branch, tip := range next {
		if tip != tips[branch] {
			continue
		}
		ref := subtaskRefs + branch
		if info, err := root.Lstat(filepath.FromSlash(ref)); err == nil && info.IsDir() {
			_ = root.Remove(filepath.FromSlash(ref)) // only when it is empty
		}
		if err := putFile(root, ref, []byte(tip+"\n")); err != nil {
			// A ref of the agent's is where this one needs a folder, or the
			// other way round.
			left = append(left, branch)
		}
	}
	slices.Sort(left)
	return left, nil
}

// offered reports whether the folder's ref for a subtask's branch can be set
// or removed: it is not there, holds what it was given, or was moved to a
// commit that the repository has too. Any other is the agent's own.
func offered(ctx context.Context, root *os.Root, packed string, st *taskState, branch, tip string) (bool, error) {
	ref := subtaskRefs + branch
	now, err := readRooted(root, ref, gitFileLimit)
	if err != nil {
		return false, err
	}
	if now == "" {
		now = packedRef(packed, ref)
	}
	given, known := st.Subtasks[branch]
	switch {
	case now == "" || now == tip || known && now == given:
		return true, nil
	case !known:
		return false, nil
	case !commitRE.MatchString(now):
		return true, nil // the name of another ref, which stays
	}
	have, err := commitOf(ctx, st.dir(), now)
	return have != "", err
}

// branchTips are the commits of those of branches that the repository has.
func branchTips(ctx context.Context, dir string, branches []string) (map[string]string, error) {
	tips := map[string]string{}
	if len(branches) == 0 {
		return tips, nil // for-each-ref would list every ref
	}
	args := []string{"for-each-ref", "--format=%(objectname) %(refname)"}
	wanted := map[string]bool{}
	for _, b := range branches {
		wanted[b] = true
		args = append(args, "refs/heads/"+b)
	}
	out, err := hostGit(ctx, dir, nil, args...)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		commit, ref, _ := strings.Cut(line, " ")
		// A pattern also matches what is below it.
		if branch := shortRef(ref); commitRE.MatchString(commit) && wanted[branch] {
			tips[branch] = commit
		}
	}
	return tips, nil
}

// holdSubtasks keeps the commits of next in the repository for as long as the
// folder is there: the agent can have built on one whose branch is gone. An
// older commit that a newer one of the same branch contains needs no ref.
func (s *Store) holdSubtasks(ctx context.Context, st *taskState, next map[string]string) error {
	dir := st.dir()
	held := map[string]bool{}
	for _, c := range st.Held {
		held[c] = true
	}
	for branch, tip := range next {
		if !held[tip] {
			if _, err := hostGit(ctx, dir, nil, "update-ref", holdRefs+st.Key+"/"+subtaskHolds+tip, tip); err != nil {
				return err
			}
			held[tip] = true
		}
		old := st.Subtasks[branch]
		if old == tip || !held[old] {
			continue
		}
		in, err := isAncestor(ctx, dir, old, tip)
		if err != nil {
			return err
		}
		if in {
			if _, err := hostGit(ctx, dir, nil, "update-ref", "-d", holdRefs+st.Key+"/"+subtaskHolds+old); err != nil {
				return err
			}
			delete(held, old)
		}
	}
	st.Held = slices.Sorted(maps.Keys(held))
	return nil
}

// holds are the names under holdRefs of what the folder borrows.
func (st *taskState) holds() []string {
	out := []string{"branch", "target", "index"}
	if st != nil {
		for _, c := range st.Held {
			out = append(out, subtaskHolds+c)
		}
	}
	return out
}

// ofSubtask reports whether commit is a subtask's work, or what that was made
// on. An agent that has it checked out made nothing.
func ofSubtask(ctx context.Context, dir string, st *taskState, commit string) (bool, error) {
	if commit == "" {
		return false, nil
	}
	for _, c := range st.Held {
		if in, err := isAncestor(ctx, dir, commit, c); err != nil || in {
			return in, err
		}
	}
	return false, nil
}

// packedRef is the commit of ref in the text of a packed-refs file.
func packedRef(packed, ref string) string {
	for _, line := range strings.Split(packed, "\n") {
		if commit, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok && name == ref && commitRE.MatchString(commit) {
			return commit
		}
	}
	return ""
}

// dropRefs removes the refs of branches from the folder.
func dropRefs(root *os.Root, packed string, branches []string) error {
	if len(branches) == 0 {
		return nil
	}
	drop, kept := map[string]bool{}, []string{}
	for _, b := range branches {
		drop[subtaskRefs+b] = true
	}
	lines := strings.Split(packed, "\n")
	for _, line := range lines {
		if _, ref, ok := strings.Cut(strings.TrimSpace(line), " "); !ok || !drop[ref] {
			kept = append(kept, line)
		}
	}
	// The packed one goes first, or it would show once the other is gone.
	if len(kept) != len(lines) {
		if err := putFile(root, "packed-refs", []byte(strings.Join(kept, "\n")+"\n")); err != nil {
			return err
		}
	}
	for ref := range drop {
		_ = root.Remove(filepath.FromSlash("logs/" + ref))
		if err := root.Remove(filepath.FromSlash(ref)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("git guard: %w", err)
		}
		// Folders left empty would be in the way of a branch of that name.
		for dir := path.Dir(ref); dir+"/" != subtaskRefs; dir = path.Dir(dir) {
			if root.Remove(filepath.FromSlash(dir)) != nil {
				break
			}
		}
	}
	return nil
}
