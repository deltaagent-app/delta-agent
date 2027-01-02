package taskhome

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/container"
)

// Login is the signing in of one agent for its sandboxed tasks: a home made
// for it alone, with the sign-in folder linked in, and nothing of the home
// every container shares.
type Login struct {
	// Home is the home the agent's own login command runs in.
	Home string
	// Mounts are the home and the sign-in folder, both writable.
	Mounts []container.Mount

	agent, dir string
}

// NewLogin makes the home to sign agent in with. Close removes it.
func NewLogin(dataDir, agent string) (*Login, error) {
	dir := SignInDir(dataDir, agent)
	if dir == "" {
		return nil, fmt.Errorf("%s has no sign-in folder of its own", agent)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the sign-in folder: %w", err)
	}
	home, err := os.MkdirTemp(filepath.Dir(dir), "login-")
	if err != nil {
		return nil, fmt.Errorf("create a home to sign in with: %w", err)
	}
	l := &Login{Home: home, Mounts: []container.Mount{{Source: home}, {Source: dir}}, agent: agent, dir: dir}
	if err := container.EnsureHome(home); err != nil {
		return nil, errors.Join(err, l.Close())
	}
	if err := linkSignIn(home, dir, agent); err != nil {
		return nil, errors.Join(err, l.Close())
	}
	return l, nil
}

// Finish puts a sign-in that the agent wrote in the place of the link into
// the folder, and reports whether the folder holds a sign-in now.
func (l *Login) Finish() (bool, error) {
	s := signIns[l.agent]
	for rel, file := range s.links {
		if file != s.file {
			continue
		}
		path := filepath.Join(l.Home, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		if err := os.Chmod(path, 0o600); err != nil {
			return false, fmt.Errorf("store the sign-in: %w", err)
		}
		if err := os.Rename(path, filepath.Join(l.dir, file)); err != nil {
			return false, fmt.Errorf("store the sign-in: %w", err)
		}
	}
	signedIn, _ := SignedIn(filepath.Dir(filepath.Dir(filepath.Dir(l.dir))), l.agent)
	return signedIn, nil
}

// Close removes the home the sign-in ran in; the sign-in folder stays.
func (l *Login) Close() error { return os.RemoveAll(l.Home) }
