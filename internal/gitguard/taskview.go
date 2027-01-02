package gitguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// TaskView describes the Git folder a task has for a container that runs the
// task's code beside its agent, such as a check: what the agent left there,
// all of it read-only. It takes no commits and brings nothing up to date. A
// task that should have a folder and has none is refused, since the
// repository itself shows more than its agent saw. The Repo of a workspace
// without a repository is empty.
func (s *Store) TaskView(ctx context.Context, spec TaskSpec) (*Repo, error) {
	if s == nil {
		return nil, errors.New("git guard: no store")
	}
	if !taskKeyRE.MatchString(spec.Key) {
		return nil, fmt.Errorf("git guard: %q cannot name a Git folder", spec.Key)
	}
	ctx, cancel := context.WithTimeout(ctx, isolateTimeout)
	defer cancel()
	ws, err := s.isolate(ctx, spec.Dir, Options{})
	if err != nil {
		return nil, err
	}
	defer s.lockTask(spec.Key)()
	if ws == nil || ws.Common == "" {
		return &Repo{}, nil
	}
	st, err := s.readTask(spec.Key)
	if err != nil {
		return nil, err
	}
	if st == nil || st.Workspace != ws.Path || st.GitDir != ws.GitDir || st.Common != ws.Common {
		return nil, unsupported("it has none for %s any more. Start the task again", ws.Path)
	}
	if _, err := os.Lstat(filepath.Join(s.taskDir(spec.Key), "git")); err != nil {
		return nil, fmt.Errorf("git guard: the Git folder of task %s: %w", spec.Key, err)
	}
	settings, err := repositoryConfig(ctx, ws.Path)
	if err != nil {
		return nil, err
	}
	stores, err := objectStores(filepath.Join(ws.Common, "objects"))
	if err != nil {
		return nil, err
	}
	out, err := s.taskMounts(ws, spec, stores, settings)
	if err != nil {
		return nil, err
	}
	for i := range out.Mounts {
		out.Mounts[i].ReadOnly = true
	}
	return out, nil
}
