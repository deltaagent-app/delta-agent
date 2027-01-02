package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

func TestStartCloneRefusesBadInput(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	parent := t.TempDir()
	if err := os.Mkdir(filepath.Join(parent, "taken"), 0o755); err != nil {
		t.Fatal(err)
	}
	ran := false
	o.cloneInto = func(context.Context, worktree.CloneOptions) error { ran = true; return nil }
	ssh := mustCreateConnection(t, o, ConnectionInput{Name: sp("github"), Kind: sp("api"),
		Env: map[string]*string{"GH_TOKEN": sp("tok")}})
	plain := mustCreateConnection(t, o, ConnectionInput{Name: sp("docs"), Kind: sp("api"),
		Env: map[string]*string{"DOCS_KEY": sp("k")}})
	off := mustCreateConnection(t, o, ConnectionInput{Name: sp("old"), Kind: sp("api"), Enabled: bp(false),
		Env: map[string]*string{"GITHUB_TOKEN": sp("tok")}})
	for _, tc := range []struct {
		name string
		in   CloneInput
		want error
	}{
		{"local path", CloneInput{RunsIn: "host", URL: "/srv/repo", Parent: parent}, ErrInvalid},
		{"token in url", CloneInput{RunsIn: "host", URL: "https://x:y@github.com/o/r.git", Parent: parent}, ErrInvalid},
		{"option as branch", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: parent, Branch: "--upload-pack=x"}, ErrInvalid},
		{"relative parent", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: "repos"}, ErrInvalid},
		{"missing parent", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: filepath.Join(parent, "nope")}, ErrInvalid},
		{"bad name", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: parent, Name: "../up"}, ErrInvalid},
		{"existing folder", CloneInput{RunsIn: "host", URL: "https://github.com/o/taken.git", Parent: parent}, ErrConflict},
		{"unknown connection", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: parent, ConnectionID: "con_nope"}, ErrNotFound},
		{"token over ssh", CloneInput{RunsIn: "host", URL: "git@github.com:o/r.git", Parent: parent, ConnectionID: ssh.ID}, ErrInvalid},
		{"token over http", CloneInput{RunsIn: "host", URL: "http://github.com/o/r.git", Parent: parent, ConnectionID: ssh.ID}, ErrInvalid},
		{"token for another host", CloneInput{RunsIn: "host", URL: "https://gitlab.com/o/r.git", Parent: parent, ConnectionID: ssh.ID}, ErrInvalid},
		{"connection without a token", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: parent, ConnectionID: plain.ID}, ErrInvalid},
		{"switched-off connection", CloneInput{RunsIn: "host", URL: "https://github.com/o/r.git", Parent: parent, ConnectionID: off.ID}, ErrInvalid},
	} {
		if _, err := o.StartClone(ctx, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if ran {
		t.Error("a refused clone ran git")
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 1 {
		t.Errorf("refused clones left folders: %v", entries)
	}
}

// fakeClone stands in for git: it reports progress, then waits for release
// or a cancel, removing the folder when cancelled as the real one does.
type fakeClone struct {
	started chan worktree.CloneOptions
	release chan error
}

func newFakeClone(o *Orchestrator) *fakeClone {
	f := &fakeClone{started: make(chan worktree.CloneOptions, 8), release: make(chan error, 8)}
	o.cloneInto = func(ctx context.Context, opts worktree.CloneOptions) error {
		opts.Progress(worktree.CloneProgress{Phase: worktree.CloneReceiving, Percent: 40, Transfer: "1.00 MiB | 2.00 MiB/s"})
		f.started <- opts
		select {
		case err := <-f.release:
			if err != nil {
				_ = os.RemoveAll(opts.Dir)
			}
			return err
		case <-ctx.Done():
			_ = os.RemoveAll(opts.Dir)
			return fmt.Errorf("%w: %w", worktree.ErrCloneCanceled, ctx.Err())
		}
	}
	return f
}

func (f *fakeClone) waitStarted(t *testing.T) worktree.CloneOptions {
	t.Helper()
	select {
	case opts := <-f.started:
		return opts
	case <-time.After(testWaitBound(t)):
		t.Fatal("the clone never started")
		return worktree.CloneOptions{}
	}
}

// waitCloneState polls a job until it reaches state.
func waitCloneState(t *testing.T, o *Orchestrator, id, state string) CloneJob {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		job, err := o.GetCloneJob(id)
		if err != nil {
			t.Fatal(err)
		}
		if job.State == state {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("clone %s is %s, want %s", id, job.State, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A clone goes in the projects root by default, which is created; its job
// reports git's progress while it runs and its folder once done.
func TestCloneJobLifecycle(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "projects")
	cfg := *o.conf()
	cfg.Git.ProjectsRoot = root
	o.cfg.Store(&cfg)
	fake := newFakeClone(o)

	job, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://github.com/owner/atlas.git", Branch: " release/2 "})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "atlas")
	if job.State != CloneRunning || job.Path != want || job.Name != "atlas" || job.Branch != "release/2" || job.Phase != worktree.CloneConnecting {
		t.Fatalf("started job = %+v", job)
	}
	opts := fake.waitStarted(t)
	if opts.Dir != want || opts.Branch != "release/2" || opts.Credential != nil {
		t.Fatalf("clone options = %+v", opts)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Fatalf("the clone's folder was not made: %v", err)
	}
	running, err := o.GetCloneJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if running.Phase != worktree.CloneReceiving || running.Percent != 40 || running.Transfer != "1.00 MiB | 2.00 MiB/s" {
		t.Fatalf("progress = %+v", running)
	}
	// The same folder again is refused while the first clone runs.
	if _, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://github.com/owner/atlas.git"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second clone into the same folder = %v, want ErrConflict", err)
	}

	fake.release <- nil
	done := waitCloneState(t, o, job.ID, CloneDone)
	if done.Percent != 100 || done.EndedAt == nil || done.Error != "" {
		t.Fatalf("finished job = %+v", done)
	}
	if _, err := o.GetCloneJob("cln_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown job = %v, want ErrNotFound", err)
	}
}

// A failed clone keeps its reason without the package prefix; a cancelled
// one ends canceled with its folder gone; a fourth clone waits for one of
// three to end.
func TestCloneJobFailCancelAndLimit(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	parent := t.TempDir()
	fake := newFakeClone(o)
	start := func(name string) CloneJob {
		t.Helper()
		job, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://github.com/owner/" + name + ".git", Parent: parent})
		if err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
		fake.waitStarted(t)
		return job
	}

	failing := start("broken")
	fake.release <- fmt.Errorf("%w: the host could not be reached", worktree.ErrClone)
	failed := waitCloneState(t, o, failing.ID, CloneFailed)
	if failed.Error != "the host could not be reached" {
		t.Fatalf("failed job error = %q", failed.Error)
	}

	a, b, c := start("a"), start("b"), start("c")
	if _, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://github.com/owner/d.git", Parent: parent}); !errors.Is(err, ErrConflict) {
		t.Fatalf("fourth running clone = %v, want ErrConflict", err)
	}
	canceled, err := o.CancelCloneJob(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.State != CloneCanceled || canceled.EndedAt == nil {
		t.Fatalf("cancelled job = %+v", canceled)
	}
	if _, err := os.Stat(a.Path); !os.IsNotExist(err) {
		t.Fatalf("a cancelled clone left its folder: %v", err)
	}
	// Cancelling an ended job returns it as it is.
	if again, err := o.CancelCloneJob(ctx, failing.ID); err != nil || again.State != CloneFailed {
		t.Fatalf("cancel of a failed job = %+v, %v", again, err)
	}
	if _, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://github.com/owner/d.git", Parent: parent}); err != nil {
		t.Fatalf("a clone after one ended = %v", err)
	}
	fake.waitStarted(t)
	if _, err := o.CancelCloneJob(ctx, "cln_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel of an unknown job = %v, want ErrNotFound", err)
	}
	// Close stops the rest and waits for them to remove their folders.
	o.Close()
	for _, job := range []CloneJob{b, c} {
		if got, _ := o.GetCloneJob(job.ID); got.State != CloneCanceled {
			t.Errorf("after Close %s is %s, want canceled", job.Name, got.State)
		}
		if _, err := os.Stat(job.Path); !os.IsNotExist(err) {
			t.Errorf("Close left %s behind: %v", job.Path, err)
		}
	}
	if _, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://github.com/owner/e.git", Parent: parent}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("clone after Close = %v, want ErrUnavailable", err)
	}
}

// The options name the connections whose token is for the URL's host, never
// their tokens, and a clone with one passes its token to git for that host.
func TestCloneWithConnection(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	mustCreateConnection(t, o, ConnectionInput{Name: sp("github"), Kind: sp("api"),
		URL: sp("https://api.github.com"), Env: map[string]*string{"GH_TOKEN": sp("gh-secret")}})
	gl := mustCreateConnection(t, o, ConnectionInput{Name: sp("gitlab"), Kind: sp("api"),
		Env: map[string]*string{"GITLAB_TOKEN": sp("gl-secret"), "GITLAB_HOST": sp("https://git.example.org/")}})
	mustCreateConnection(t, o, ConnectionInput{Name: sp("docs"), Kind: sp("api"),
		Env: map[string]*string{"DOCS_KEY": sp("k")}})

	for url, want := range map[string]string{
		"https://github.com/o/r.git":      "github",
		"https://git.example.org/g/r.git": "gitlab",
		"https://gitlab.com/g/r.git":      "",
		"git@github.com:o/r.git":          "",
		"":                                "",
		"not a url":                       "",
	} {
		options, err := o.CloneOptions(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, c := range options.Credentials {
			names = append(names, c.Name)
		}
		if strings.Join(names, ",") != want {
			t.Errorf("options for %q = %v, want %q", url, names, want)
		}
		if options.Root == "" {
			t.Errorf("options for %q have no root", url)
		}
	}

	fake := newFakeClone(o)
	job, err := o.StartClone(ctx, CloneInput{RunsIn: "host", URL: "https://git.example.org/g/repo.git", Parent: t.TempDir(), ConnectionID: gl.ID})
	if err != nil {
		t.Fatal(err)
	}
	opts := fake.waitStarted(t)
	if job.Connection != "gitlab" || opts.Credential == nil ||
		*opts.Credential != (worktree.CloneCredential{Host: "git.example.org", Username: "oauth2", Token: "gl-secret"}) {
		t.Fatalf("job = %+v, credential = %+v", job, opts.Credential)
	}
	fake.release <- nil
	waitCloneState(t, o, job.ID, CloneDone)
}

func TestGitCredential(t *testing.T) {
	for name, tc := range map[string]struct {
		c    model.Connection
		want worktree.CloneCredential
		ok   bool
	}{
		"gh cli": {model.Connection{Env: map[string]string{"GH_TOKEN": "t"}},
			worktree.CloneCredential{Host: "github.com", Username: "x-access-token", Token: "t"}, true},
		"github enterprise": {model.Connection{Env: map[string]string{"GITHUB_TOKEN": "t", "GH_HOST": "GHE.corp.example"}},
			worktree.CloneCredential{Host: "ghe.corp.example", Username: "x-access-token", Token: "t"}, true},
		"github mcp server": {model.Connection{URL: "https://api.githubcopilot.com/mcp/", Headers: map[string]string{"authorization": "Bearer  t "}},
			worktree.CloneCredential{Host: "github.com", Username: "x-access-token", Token: "t"}, true},
		"gitlab default host": {model.Connection{Env: map[string]string{"GITLAB_TOKEN": "t"}},
			worktree.CloneCredential{Host: "gitlab.com", Username: "oauth2", Token: "t"}, true},
		"gitlab mcp api url": {model.Connection{Env: map[string]string{"GITLAB_PERSONAL_ACCESS_TOKEN": "t", "GITLAB_API_URL": "https://gl.example:8443/api/v4"}},
			worktree.CloneCredential{Host: "gl.example:8443", Username: "oauth2", Token: "t"}, true},
		"bearer for another api": {model.Connection{URL: "https://mcp.example.com", Headers: map[string]string{"Authorization": "Bearer t"}}, worktree.CloneCredential{}, false},
		"no token":               {model.Connection{Env: map[string]string{"GH_TOKEN": "  "}}, worktree.CloneCredential{}, false},
	} {
		got, ok := gitCredential(tc.c)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: gitCredential = %+v, %v; want %+v, %v", name, got, ok, tc.want, tc.ok)
		}
	}
}
