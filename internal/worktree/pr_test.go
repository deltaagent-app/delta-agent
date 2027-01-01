package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// stubGH puts a fake gh first on PATH. It records every call's arguments, one
// per line, in the returned log file, and behaves according to the variables
// STUB_GH_AUTH (fail: auth status exits 1) and STUB_GH_CREATE (exists: the
// request is already open). It never talks to a network.
func stubGH(t *testing.T) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
for arg in "$@"; do printf '%s\n' "$arg" >> "` + logPath + `"; done
printf -- '--\n' >> "` + logPath + `"
if [ "$1" = "auth" ]; then
  if [ -n "$STUB_GH_REDIRECT" ]; then git remote set-url --push origin "$STUB_GH_REDIRECT" || exit 1; fi
  if [ "$STUB_GH_AUTH" = "fail" ]; then
    echo "You are not logged into any GitHub hosts. To log in, run: gh auth login" >&2
    exit 1
  fi
  echo "Logged in to github.com"
  exit 0
fi
if [ "$1" = "pr" ] && [ "$2" = "create" ]; then
  if [ "$STUB_GH_CREATE" = "exists" ]; then
    echo 'a pull request for branch "x" into branch "main" already exists:' >&2
    echo "https://github.example/acme/repo/pull/7" >&2
    exit 1
  fi
  echo "Creating pull request for x into main"
  echo
  echo "https://github.example/acme/repo/pull/42"
  exit 0
fi
echo "unexpected gh call: $*" >&2
exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// pathWithoutGH leaves only git on PATH, so gh cannot be found.
func pathWithoutGH(t *testing.T) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(dir, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// prRepo is a repository with a bare origin, main pushed, and a task worktree
// on a branch with one commit.
func prRepo(t *testing.T) (repo, bare, wtPath, branch string) {
	t.Helper()
	ctx := context.Background()
	repo = newTestRepo(t)
	bare = filepath.Join(t.TempDir(), "origin.git")
	runGit(t, repo, "init", "--bare", bare)
	runGit(t, repo, "remote", "add", "origin", bare)
	runGit(t, repo, "push", "origin", "main")
	m := New(filepath.Join(t.TempDir(), "worktrees"))
	wt, err := m.Create(ctx, repo, "tsk_pr1", "Add the feature")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt.Path, "feature.txt"), "feature\n")
	runGit(t, wt.Path, "add", ".")
	runGit(t, wt.Path, "commit", "-m", "feature")
	return repo, bare, wt.Path, wt.Branch
}

func onGitHub(t *testing.T, repo, remote, bare string) {
	t.Helper()
	runGit(t, repo, "remote", "set-url", remote, "git@github.example:acme/repo.git")
	runGit(t, repo, "remote", "set-url", "--push", remote, bare)
}

func remoteHas(t *testing.T, bare, branch string) bool {
	t.Helper()
	_, err := git(context.Background(), bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

func TestOpenPullRequestPushesAndCreates(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	logPath := stubGH(t)
	m := New("")
	// Shell metacharacters reach gh untouched: arguments, never a shell string.
	title := `Add the feature $(touch pwned) "quoted"`
	body := "Line one\n`rm -rf /` stays text"
	pr, err := m.OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main",
		Title: title, Body: body, Provider: ProviderGitHub,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.URL != "https://github.example/acme/repo/pull/42" || pr.Provider != ProviderGitHub || pr.Remote != "origin" ||
		pr.Branch != branch || pr.Base != "main" || pr.Existing {
		t.Fatalf("pr = %+v", pr)
	}
	if !remoteHas(t, bare, branch) {
		t.Fatal("branch was not pushed to the remote")
	}
	local := strings.TrimSpace(runGit(t, repo, "rev-parse", branch))
	remote := strings.TrimSpace(runGit(t, bare, "rev-parse", branch))
	if local != remote {
		t.Fatalf("remote %s = %s, local %s", branch, remote, local)
	}
	calls := readLog(t, logPath)
	want := strings.Join([]string{"pr", "create", "--head=" + branch, "--title=" + title,
		"--body=Line one", "`rm -rf /` stays text", "--repo=github.example/acme/repo", "--base=main", "--"}, "\n")
	if !strings.Contains(calls, "auth\nstatus\n--\n") || !strings.Contains(calls, want) {
		t.Fatalf("gh calls:\n%s\nwant to contain:\n%s", calls, want)
	}
	if _, err := os.Stat(filepath.Join(repo, "pwned")); err == nil {
		t.Fatal("the title was evaluated by a shell")
	}
	// get-regexp exits 1 when nothing matches, which is the expected case.
	if out, _ := git(context.Background(), repo, "config", "--get-regexp", "^branch\\."); strings.Contains(out, branch) {
		t.Fatalf("push wrote upstream config: %s", out)
	}
}

func TestOpenPullRequestAlreadyOpen(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	stubGH(t)
	t.Setenv("STUB_GH_CREATE", "exists")
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t",
		Provider: ProviderGitHub,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if !pr.Existing || pr.URL != "https://github.example/acme/repo/pull/7" {
		t.Fatalf("pr = %+v", pr)
	}
}

func TestOpenPullRequestPreconditions(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, repo, wtPath string) PullRequestInput
		want  error
	}{
		{
			name: "missing branch",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGH(t)
				return PullRequestInput{Repo: repo, Worktree: wtPath, Branch: "platform/nope", Title: "t"}
			},
			want: ErrBranchMissing,
		},
		{
			name: "uncommitted changes",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGH(t)
				writeFile(t, filepath.Join(wtPath, "loose.txt"), "not committed\n")
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t"}
			},
			want: ErrDirty,
		},
		{
			name: "no remote",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGH(t)
				runGit(t, repo, "remote", "remove", "origin")
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t"}
			},
			want: ErrNoRemote,
		},
		{
			name: "several remotes, none obvious",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGH(t)
				runGit(t, repo, "remote", "rename", "origin", "fork")
				runGit(t, repo, "remote", "add", "other", t.TempDir())
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t"}
			},
			want: ErrNoRemote,
		},
		{
			name: "gh missing",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				pathWithoutGH(t)
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t"}
			},
			want: ErrGHMissing,
		},
		{
			name: "gh signed out",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGH(t)
				t.Setenv("STUB_GH_AUTH", "fail")
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t"}
			},
			want: ErrGHAuth,
		},
		{
			name: "provider not chosen and not detectable",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGH(t)
				stubGLab(t)
				// The remote is a local path: neither GitHub nor GitLab.
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t", Provider: "-"}
			},
			want: ErrProviderUnknown,
		},
		{
			name: "glab missing",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				pathWithoutGH(t)
				stubGH(t) // gh being installed does not help a GitLab request
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t", Provider: ProviderGitLab}
			},
			want: ErrGLabMissing,
		},
		{
			name: "glab signed out",
			setup: func(t *testing.T, repo, wtPath string) PullRequestInput {
				stubGLab(t)
				t.Setenv("STUB_GLAB_AUTH", "fail")
				return PullRequestInput{Repo: repo, Worktree: wtPath, Title: "t", Provider: ProviderGitLab}
			},
			want: ErrGLabAuth,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, bare, wtPath, branch := prRepo(t)
			in := tc.setup(t, repo, wtPath)
			if in.Branch == "" {
				in.Branch = branch
			}
			switch in.Provider {
			case "":
				in.Provider = ProviderGitHub
			case "-":
				in.Provider = "" // detect
			}
			_, err := New("").OpenPullRequest(ctx, in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if remoteHas(t, bare, branch) {
				t.Fatal("a refused request still pushed the branch")
			}
		})
	}
}

func TestOpenPullRequestRefusesUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	repo, bare, wtPath, branch := prRepo(t)
	logPath := stubGH(t)
	if err := os.Chmod(filepath.Dir(wtPath), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(wtPath), 0o755) })
	if _, err := os.Stat(wtPath); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}

	_, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t",
		Provider: ProviderGitHub,
	})
	if !errors.Is(err, ErrInspection) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("OpenPullRequest = %v, want ErrInspection wrapping permission denied", err)
	}
	if remoteHas(t, bare, branch) {
		t.Fatal("an uninspectable worktree did not stop the push")
	}
	if calls := readLog(t, logPath); calls != "" {
		t.Fatalf("gh ran before the worktree inspection passed:\n%s", calls)
	}
}

func TestOpenPullRequestPrefersTheBaseBranchUpstream(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	stubGH(t)
	// origin exists, but main tracks "upstream": that is where the request goes.
	runGit(t, repo, "remote", "rename", "origin", "upstream")
	runGit(t, repo, "remote", "add", "origin", t.TempDir())
	runGit(t, repo, "config", "branch.main.remote", "upstream")
	onGitHub(t, repo, "upstream", bare)
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t",
		Provider: ProviderGitHub,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.Remote != "upstream" || !remoteHas(t, bare, branch) {
		t.Fatalf("pr = %+v; pushed to upstream: %v", pr, remoteHas(t, bare, branch))
	}
}

// stubGLab puts a fake glab first on PATH, like stubGH. STUB_GLAB_AUTH=fail
// makes every auth status exit 1; host-only fails the plain call and passes
// the one that names --hostname, as glab versions that check every known host
// do. STUB_GLAB_CREATE=exists answers mr create with GitLab's 409, whose only
// URL is the API endpoint; glab api then finds the open request.
func stubGLab(t *testing.T) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
for arg in "$@"; do printf '%s\n' "$arg" >> "` + logPath + `"; done
printf -- '--\n' >> "` + logPath + `"
if [ "$1" = "auth" ]; then
  case "$STUB_GLAB_AUTH" in
    fail) echo "x gitlab.example.com: API call failed: 401 Unauthorized" >&2; exit 1 ;;
    host-only)
      case "$3" in --hostname=*) echo "Logged in to ${3#--hostname=}"; exit 0 ;; esac
      echo "x gitlab.com: no token found" >&2; exit 1 ;;
  esac
  echo "Logged in to gitlab.example.com"
  exit 0
fi
if [ "$1" = "mr" ] && [ "$2" = "create" ]; then
  if [ "$STUB_GLAB_CREATE" = "exists" ]; then
    echo "POST https://gitlab.example.com/api/v4/projects/acme%2Frepo/merge_requests: 409 {message: [Another open merge request already exists for this source branch: !7]}" >&2
    exit 1
  fi
  printf '\033[32m!42\033[0m Add the feature (x)\n https://gitlab.example.com/acme/repo/-/merge_requests/42\n'
  exit 0
fi
if [ "$1" = "api" ]; then
  case "$3" in
    */merge_requests*) echo '[{"source_project_id":23,"web_url":"https://gitlab.example.com/acme/repo/-/merge_requests/6"},{"source_project_id":12,"web_url":"https://gitlab.example.com/acme/repo/-/merge_requests/7"}]' ;;
    *) echo '{"id":12}' ;;
  esac
  exit 0
fi
echo "unexpected glab call: $*" >&2
exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "glab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// onGitLab makes origin's fetch address a GitLab URL while pushes still go to
// the local bare repository, so detection sees GitLab and nothing leaves disk.
func onGitLab(t *testing.T, repo, bare string) {
	t.Helper()
	runGit(t, repo, "remote", "set-url", "origin", "https://ci:s3cret@gitlab.example.com/acme/repo.git")
	runGit(t, repo, "remote", "set-url", "--push", "origin", bare)
}

func TestOpenMergeRequestWithGLab(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitLab(t, repo, bare)
	logPath := stubGLab(t)
	title := `-t is not a flag $(touch pwned)`
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main",
		Title: title, Body: "Why\n\nBecause.", Provider: ProviderGitLab,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.URL != "https://gitlab.example.com/acme/repo/-/merge_requests/42" || pr.Provider != ProviderGitLab ||
		pr.Remote != "origin" || pr.Existing || !remoteHas(t, bare, branch) {
		t.Fatalf("pr = %+v (pushed %v)", pr, remoteHas(t, bare, branch))
	}
	calls := readLog(t, logPath)
	want := strings.Join([]string{"mr", "create", "--source-branch=" + branch, "--title=" + title,
		"--description=Why", "", "Because.", "--yes", "--repo=https://gitlab.example.com/acme/repo", "--target-branch=main", "--"}, "\n")
	if !strings.Contains(calls, "auth\nstatus\n--\n") || !strings.Contains(calls, want) {
		t.Fatalf("glab calls:\n%s\nwant to contain:\n%s", calls, want)
	}
	if _, err := os.Stat(filepath.Join(repo, "pwned")); err == nil {
		t.Fatal("the title was evaluated by a shell")
	}
}

func TestOpenMergeRequestDetectsGitLabFromTheRemote(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitLab(t, repo, bare)
	logPath := stubGLab(t)
	stubGH(t) // installed, but the remote says GitLab
	t.Setenv("STUB_GLAB_AUTH", "host-only")
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, Title: "t",
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.Provider != ProviderGitLab || !strings.Contains(pr.URL, "/-/merge_requests/42") {
		t.Fatalf("pr = %+v", pr)
	}
	calls := readLog(t, logPath)
	if !strings.Contains(calls, "auth\nstatus\n--hostname=gitlab.example.com\n--\n") {
		t.Fatalf("a failed plain auth status was not retried for the remote's host:\n%s", calls)
	}
	if strings.Contains(calls, "--target-branch") {
		t.Fatalf("no base branch should leave the target to GitLab:\n%s", calls)
	}
}

func TestOpenMergeRequestAlreadyOpen(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitLab(t, repo, bare)
	logPath := stubGLab(t)
	t.Setenv("STUB_GLAB_CREATE", "exists")
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t",
		Provider: ProviderGitLab,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	// The API endpoint in the 409 must never be taken for the request.
	if !pr.Existing || pr.URL != "https://gitlab.example.com/acme/repo/-/merge_requests/7" {
		t.Fatalf("pr = %+v", pr)
	}
	if calls := readLog(t, logPath); !strings.Contains(calls, "projects/acme%2Frepo/merge_requests?source_branch="+url.QueryEscape(branch)+"&state=opened&target_branch=main") {
		t.Fatalf("existing request was not looked up by branch:\n%s", calls)
	}
}

func TestOpenPullRequestRejectsAnUnknownProvider(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	_, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, Title: "t", Provider: "unknown-forge",
	})
	if err == nil || !strings.Contains(err.Error(), "unknown provider") || remoteHas(t, bare, branch) {
		t.Fatalf("err = %v", err)
	}
}

func TestPullRequestTarget(t *testing.T) {
	ctx := context.Background()
	repo, bare, _, branch := prRepo(t)
	onGitLab(t, repo, bare)
	pathWithoutGH(t)
	logPath := stubGLab(t)
	target, err := New("").PullRequestTarget(ctx, repo, branch, "HEAD")
	if err != nil {
		t.Fatalf("PullRequestTarget: %v", err)
	}
	if target.Remote != "origin" || target.Detected != ProviderGitLab ||
		target.RemoteURL != "https://gitlab.example.com/acme/repo.git" || target.RemoteError != "" {
		t.Fatalf("target = %+v", target)
	}
	if len(target.Providers) != 5 ||
		target.Providers[0].Provider != ProviderGitHub || target.Providers[0].Installed ||
		target.Providers[1].Provider != ProviderGitLab || !target.Providers[1].Installed ||
		target.Providers[1].Noun != "merge request" || target.Providers[1].CLI != "glab" ||
		target.Providers[2].Provider != ProviderAzureDevOps || target.Providers[2].Installed ||
		target.Providers[2].Label != "Azure DevOps" || target.Providers[2].Noun != "pull request" ||
		target.Providers[2].CLI != "az" || target.Providers[3].Provider != ProviderGitea || target.Providers[4].Provider != ProviderBitbucket {
		t.Fatalf("providers = %+v", target.Providers)
	}
	if remoteHas(t, bare, branch) || readLog(t, logPath) != "" {
		t.Fatal("reading the target pushed or ran glab")
	}

	runGit(t, repo, "remote", "remove", "origin")
	target, err = New("").PullRequestTarget(ctx, repo, branch, "main")
	if err != nil || target.Remote != "" || !strings.Contains(target.RemoteError, "no remote") {
		t.Fatalf("no remote: target = %+v, err = %v", target, err)
	}
	if _, err := New("").PullRequestTarget(ctx, t.TempDir(), branch, ""); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("not a repository: err = %v", err)
	}
}

func TestDetectProvider(t *testing.T) {
	cases := map[string]Provider{
		"git@codeberg.org:acme/repo.git":                 ProviderGitea,
		"ssh://git@forgejo.example:2222/acme/repo":       ProviderGitea,
		"https://gitea.example/acme/repo":                ProviderGitea,
		"git@bitbucket.org:acme/repo.git":                ProviderBitbucket,
		"https://github.com/acme/repo.git":               ProviderGitHub,
		"git@github.com:acme/repo.git":                   ProviderGitHub,
		"ssh://git@ssh.github.com:443/acme/repo.git":     ProviderGitHub,
		"https://github.acme.corp/acme/repo":             ProviderGitHub,
		"https://gitlab.com/group/sub/repo.git":          ProviderGitLab,
		"git@gitlab.com:group/repo.git":                  ProviderGitLab,
		"https://ci:token@gitlab.acme.io/group/repo":     ProviderGitLab,
		"ssh://git@gitlab.internal:2222/group/repo":      ProviderGitLab,
		"https://dev.azure.com/acme/Proj/_git/repo":      ProviderAzureDevOps,
		"git@ssh.dev.azure.com:v3/acme/Proj/repo":        ProviderAzureDevOps,
		"https://acme.visualstudio.com/Proj/_git/repo":   ProviderAzureDevOps,
		"https://tfs.acme.local/tfs/Main/Proj/_git/repo": ProviderAzureDevOps,
		"https://git.acme.io/group/repo.git":             "",
		"/srv/git/repo.git":                              "",
		"../repo":                                        "",
		"file:///srv/git/github.git":                     "",
		"./has:colon/github":                             "",
		"":                                               "",
	}
	for address, want := range cases {
		if got := DetectProvider(address); got != want {
			t.Errorf("DetectProvider(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestRedactURLAndParseProvider(t *testing.T) {
	if got := RedactURL("https://ci:s3cret@gitlab.example.com/acme/repo.git"); got != "https://gitlab.example.com/acme/repo.git" {
		t.Errorf("RedactURL = %q", got)
	}
	if got := RedactURL("git@github.com:acme/repo.git"); got != "git@github.com:acme/repo.git" {
		t.Errorf("RedactURL(scp) = %q", got)
	}
	for in, want := range map[string]Provider{"": "", " GitLab ": ProviderGitLab, "github": ProviderGitHub,
		"Azure-DevOps": ProviderAzureDevOps} {
		if got, ok := ParseProvider(in); !ok || got != want {
			t.Errorf("ParseProvider(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := ParseProvider("unknown-forge"); ok {
		t.Error("ParseProvider accepted unknown-forge")
	}
}

// envValue is the value the last entry for name in env sets, as exec.Cmd
// resolves duplicates, and whether there is one.
func envValue(env []string, name string) (string, bool) {
	value, found := "", false
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			value, found = v, true
		}
	}
	return value, found
}

func TestProviderEnvForwardsAzureSettingsThroughWSLENV(t *testing.T) {
	azure := []string{"AZURE_CORE_NO_COLOR", "AZURE_CORE_ONLY_SHOW_ERRORS",
		"AZURE_CORE_DISABLE_CONFIRM_PROMPT", "AZURE_EXTENSION_USE_DYNAMIC_INSTALL",
		"NO_COLOR", "GIT_TERMINAL_PROMPT"}
	for _, tc := range []struct {
		name, existing, want string
	}{
		{"unset", "", strings.Join(azure, ":")},
		{"keeps the existing names", "WT_SESSION:WT_PROFILE_ID:",
			"WT_SESSION:WT_PROFILE_ID:" + strings.Join(azure, ":")},
		{"keeps flags on other names", "USERPROFILE/p:PATH/l",
			"USERPROFILE/p:PATH/l:" + strings.Join(azure, ":")},
		{"replaces an entry for one of its names", "NO_COLOR/u:WT_SESSION::AZURE_CORE_NO_COLOR",
			"WT_SESSION:" + strings.Join(azure, ":")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WSLENV", tc.existing)
			env := ProviderAzureDevOps.Env()
			// Appended to the server's environment, the last entry wins.
			got, ok := envValue(append(os.Environ(), env...), "WSLENV")
			if !ok || got != tc.want {
				t.Fatalf("WSLENV = %q, want %q", got, tc.want)
			}
			for _, name := range azure {
				if _, ok := envValue(env, name); !ok {
					t.Errorf("Env() sets no %s, yet WSLENV names it", name)
				}
			}
		})
	}
	// gh and glab are never Windows binaries here, so their environment
	// leaves WSLENV alone.
	t.Setenv("WSLENV", "WT_SESSION")
	for _, p := range []Provider{ProviderGitHub, ProviderGitLab} {
		if v, ok := envValue(p.Env(), "WSLENV"); ok {
			t.Errorf("%s Env() sets WSLENV=%q", p, v)
		}
	}
}

func TestRequestURL(t *testing.T) {
	out := "POST https://gitlab.example.com/api/v4/projects/1/merge_requests: 201\n" +
		"\x1b[32m!3\x1b[0m title\n \x1b[4mhttps://gitlab.example.com/a/b/-/merge_requests/3\x1b[0m\n"
	if got := requestURL(out, ProviderGitLab); got != "https://gitlab.example.com/a/b/-/merge_requests/3" {
		t.Errorf("gitlab requestURL = %q", got)
	}
	if got := requestURL("see https://github.com/a/b/pull/9.", ProviderGitHub); got != "https://github.com/a/b/pull/9" {
		t.Errorf("github requestURL = %q", got)
	}
	if got := requestURL("only https://gitlab.example.com/api/v4/x", ProviderGitLab); got != "" {
		t.Errorf("an API URL was taken for a request: %q", got)
	}
}

func TestForkRequestsUseExplicitRepositories(t *testing.T) {
	for _, p := range []Provider{ProviderGitHub, ProviderGitLab} {
		t.Run(string(p), func(t *testing.T) {
			repo, bare, wt, branch := prRepo(t)
			var log, host, head, flag string
			if p == ProviderGitHub {
				log, host, head, flag = stubGH(t), "github.example", "--head=mine:"+branch, "--repo=github.example/acme/repo"
			} else {
				log, host, head, flag = stubGLab(t), "gitlab.example.com", "--head=team/mine/repo", "--repo=https://gitlab.example.com/acme/repo"
			}
			source := "mine/repo"
			if p == ProviderGitLab {
				source = "team/" + source
			}
			runGit(t, repo, "remote", "set-url", "origin", "git@"+host+":"+source+".git")
			runGit(t, repo, "remote", "set-url", "--push", "origin", bare)
			runGit(t, repo, "remote", "add", "upstream", "https://ci:private@"+host+"/acme/repo.git?token=private")
			runGit(t, repo, "config", "branch.main.remote", "upstream")
			runGit(t, repo, "config", "remote.pushDefault", "origin")
			ctx := context.Background()
			target, err := New("").PullRequestTarget(ctx, repo, branch, "main")
			if err != nil || target.Remote != "origin" || target.TargetRemote != "upstream" || target.TargetURL != "https://"+host+"/acme/repo.git" {
				t.Fatalf("target = %+v, %v", target, err)
			}
			_, err = New("").OpenPullRequest(ctx, PullRequestInput{Repo: repo, Worktree: wt, Branch: branch, BaseBranch: "main", Title: "t"})
			calls := readLog(t, log)
			if err != nil || !remoteHas(t, bare, branch) || !strings.Contains(calls, head+"\n") || !strings.Contains(calls, flag+"\n") || strings.Contains(calls, "private") {
				t.Fatalf("open = %v, calls %s", err, calls)
			}
		})
	}
}

func TestRequestPushURLAndChangedDestination(t *testing.T) {
	repo, bare, wt, branch := prRepo(t)
	ctx := context.Background()
	runGit(t, repo, "remote", "set-url", "origin", "https://github.com/team/base.git")
	runGit(t, repo, "remote", "set-url", "--push", "origin", "ssh://git@github.com:22/user/fork.git")
	target, err := New("").PullRequestTarget(ctx, repo, branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	repos, err := target.Repos(ProviderGitHub)
	if err != nil || repos.Source != "user/fork" || repos.Target != "team/base" {
		t.Fatalf("repos=%+v err=%v", repos, err)
	}
	runGit(t, repo, "remote", "set-url", "--push", "origin", bare)
	in := PullRequestInput{Repo: repo, Worktree: wt, Branch: branch, BaseBranch: "main", Title: "test", Expected: &target.RequestDestination}
	if _, err = New("").OpenPullRequest(ctx, in); !errors.Is(err, ErrNoRemote) || remoteHas(t, bare, branch) {
		t.Fatalf("changed remote: %v", err)
	}
	runGit(t, repo, "remote", "set-url", "--add", "--push", "origin", bare)
	if _, err = New("").OpenPullRequest(ctx, in); !errors.Is(err, ErrNoRemote) || remoteHas(t, bare, branch) {
		t.Fatalf("multiple pushes: %v", err)
	}
}

func TestRequestChangedMirror(t *testing.T) {
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	ctx := context.Background()
	repo, bare, wt, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	stubGH(t)
	other := filepath.Join(t.TempDir(), "other mirror.git")
	runGit(t, repo, "init", "--bare", other)
	for _, address := range []string{other, "git@github.example:acme/repo.git", "file://" + bare} {
		target, err := New("").PullRequestTarget(ctx, repo, branch, "main")
		if err != nil || target.PushURL != bare || target.RemoteURL != "git@github.example:acme/repo.git" || target.PushID == "" {
			t.Fatalf("preview = %+v, %v", target, err)
		}
		runGit(t, repo, "remote", "set-url", "--push", "origin", address)
		in := PullRequestInput{Repo: repo, Worktree: wt, Branch: branch, BaseBranch: "main", Title: "test", Expected: &target.RequestDestination}
		if _, err := New("").OpenPullRequest(ctx, in); !errors.Is(err, ErrNoRemote) || remoteHas(t, bare, branch) || remoteHas(t, other, branch) {
			t.Fatalf("changed push address %s: %v", address, err)
		}
		runGit(t, repo, "remote", "set-url", "--push", "origin", bare)
	}
}

func TestRequestRedactedPushAddress(t *testing.T) {
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	ctx := context.Background()
	repo, _, wt, branch := prRepo(t)
	stubGH(t)
	var first *PullRequestTarget
	for _, secret := range []string{"private1", "private2"} {
		runGit(t, repo, "remote", "set-url", "--push", "origin", "https://ci:"+secret+"@github.example/acme/repo.git?token="+secret+"#"+secret)
		target, err := New("").PullRequestTarget(ctx, repo, branch, "main")
		wire, _ := json.Marshal(target)
		if err != nil || target.PushURL != "https://github.example/acme/repo.git" || strings.Contains(string(wire), "private") {
			t.Fatal("unsafe or missing preview")
		}
		if first == nil {
			first = target
			continue
		}
		if first.PushID == target.PushID {
			t.Fatal("hidden URL change did not invalidate the confirmation")
		}
		for _, expected := range []*PullRequestTarget{first, target} {
			in := PullRequestInput{Repo: repo, Worktree: wt, Branch: branch, Title: "test", Expected: &expected.RequestDestination}
			if _, err := New("").OpenPullRequest(ctx, in); !errors.Is(err, ErrNoRemote) || strings.Contains(err.Error(), "private") {
				t.Fatal("unsafe push URL was not refused safely")
			}
		}
	}
}

func TestRequestRemoteChangesDuringAuth(t *testing.T) {
	ctx := context.Background()
	repo, bare, wt, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	other := filepath.Join(t.TempDir(), "other.git")
	runGit(t, repo, "init", "--bare", other)
	t.Setenv("STUB_GH_REDIRECT", other)
	stubGH(t)
	target, err := New("").PullRequestTarget(ctx, repo, branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	in := PullRequestInput{Repo: repo, Worktree: wt, Branch: branch, Title: "test", Expected: &target.RequestDestination}
	if _, err := New("").OpenPullRequest(ctx, in); !errors.Is(err, ErrNoRemote) || remoteHas(t, bare, branch) || remoteHas(t, other, branch) {
		t.Fatalf("push changed during auth: %v", err)
	}
}

func TestRequestPinnedAtGitInvocation(t *testing.T) {
	ctx := context.Background()
	repo, bare, wt, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	stubGH(t)
	other := filepath.Join(t.TempDir(), "other.git")
	runGit(t, repo, "init", "--bare", other)
	// Change the remote AND add a rewrite of the confirmed address after
	// the last Go check, immediately before the real Git reads its config.
	dir := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("ORIGINAL", bare)
	t.Setenv("REDIRECT", other)
	script := `#!/bin/sh
set -e
if case " $* " in *" push "*) true ;; *) false ;; esac; then
  "$REAL_GIT" -C "$2" remote set-url --add --push origin "$REDIRECT"
  "$REAL_GIT" -C "$2" config "url.$REDIRECT.insteadOf" "$ORIGINAL"
  "$REAL_GIT" -C "$2" config "url.$REDIRECT.pushInsteadOf" "$ORIGINAL"
fi
exec "$REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	target, err := New("").PullRequestTarget(ctx, repo, branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	in := PullRequestInput{Repo: repo, Worktree: wt, Branch: branch, Title: "test", Expected: &target.RequestDestination}
	if _, err = New("").OpenPullRequest(ctx, in); err != nil || !remoteHas(t, bare, branch) || remoteHas(t, other, branch) {
		t.Fatalf("push did not stay pinned: %v", err)
	}
	if got := runGit(t, repo, "remote", "get-url", "--push", "origin"); strings.TrimSpace(got) != other {
		t.Fatal("test failed to redirect the named remote")
	}
}
