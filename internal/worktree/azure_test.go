package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// stubAz puts a fake az first on PATH, like stubGH. STUB_AZ_EXT=missing makes
// extension show fail; STUB_AZ_AUTH=fail makes repos show fail as a signed-out
// az does; STUB_AZ_CREATE=exists answers repos pr create with TF401179, and
// repos pr list then finds request 7. Warnings go to standard error, as az
// writes them, so they must not break the JSON on standard output.
func stubAz(t *testing.T) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
for arg in "$@"; do printf '%s\n' "$arg" >> "` + logPath + `"; done
printf -- '--\n' >> "` + logPath + `"
echo "WARNING: You have 2 update(s) available. {see} https://aka.ms/x" >&2
if [ "$1" = "extension" ] && [ "$2" = "show" ]; then
  if [ "$STUB_AZ_EXT" = "missing" ]; then
    echo "ERROR: The extension azure-devops is not installed." >&2
    exit 1
  fi
  exit 0
fi
if [ "$1" = "repos" ] && [ "$2" = "show" ]; then
  if [ "$STUB_AZ_AUTH" = "fail" ]; then
    echo "ERROR: Before you can run Azure DevOps commands, you need to run the login command (az login if using AAD/MSA identity else az devops login if using PAT token) to setup credentials." >&2
    exit 1
  fi
  echo "https://dev.azure.com/acme/My%20Project/_git/repo"
  exit 0
fi
if [ "$1" = "repos" ] && [ "$2" = "pr" ] && [ "$3" = "create" ]; then
  if [ "$STUB_AZ_CREATE" = "exists" ]; then
    echo "ERROR: TF401179: An active pull request for the source and target branch already exists." >&2
    exit 1
  fi
  echo '{"pullRequestId": 42, "status": "active", "url": "https://dev.azure.com/acme/0000/_apis/git/repositories/1111/pullRequests/42",'
  echo ' "repository": {"name": "repo", "webUrl": "https://dev.azure.com/acme/My%20Project/_git/repo"}}'
  exit 0
fi
if [ "$1" = "repos" ] && [ "$2" = "pr" ] && [ "$3" = "list" ]; then
  echo '[{"pullRequestId": 7, "repository": {"webUrl": null}}]'
  exit 0
fi
echo "unexpected az call: $*" >&2
exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "az"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// onAzure makes origin's fetch address an Azure DevOps URL while pushes still
// go to the address it had, so detection sees Azure DevOps and nothing leaves
// disk.
func onAzure(t *testing.T, repo string) {
	t.Helper()
	push := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "--push", "origin"))
	runGit(t, repo, "remote", "set-url", "origin", "https://acme:s3cret@dev.azure.com/acme/My%20Project/_git/repo")
	runGit(t, repo, "remote", "set-url", "--push", "origin", push)
}

func TestOpenAzurePullRequest(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onAzure(t, repo)
	logPath := stubAz(t)
	stubGH(t) // installed, but the remote says Azure DevOps
	// az reads a value that starts with @ as a file name; these must stay text.
	secret := filepath.Join(t.TempDir(), "secret")
	writeFile(t, secret, "do not publish\n")
	title := "@" + secret + ` $(touch pwned)`
	body := "@" + secret + "\n\nWhy: because."
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: title, Body: body,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.URL != "https://dev.azure.com/acme/My%20Project/_git/repo/pullrequest/42" ||
		pr.Provider != ProviderAzureDevOps || pr.Remote != "origin" || pr.Existing || !remoteHas(t, bare, branch) {
		t.Fatalf("pr = %+v (pushed %v)", pr, remoteHas(t, bare, branch))
	}
	calls := readLog(t, logPath)
	repoArgs := "--organization=https://dev.azure.com/acme\n--project=My Project\n--repository=repo\n--detect=false\n--only-show-errors\n"
	for _, want := range []string{
		"extension\nshow\n--name=azure-devops\n--output=none\n--only-show-errors\n--\n",
		"repos\nshow\n" + repoArgs + "--query=webUrl\n--output=tsv\n--\n",
		"repos\npr\ncreate\n" + repoArgs + "--source-branch=refs/heads/" + branch + "\n--title= " + title +
			"\n--target-branch=refs/heads/main\n--description= @" + secret + "\n\nWhy: because.\n--output=json\n--\n",
	} {
		if !strings.Contains(calls, want) {
			t.Fatalf("az calls:\n%s\nwant to contain:\n%s", calls, want)
		}
	}
	if strings.Contains(calls, "s3cret") {
		t.Fatalf("the remote's credentials reached az:\n%s", calls)
	}
	if _, err := os.Stat(filepath.Join(repo, "pwned")); err == nil {
		t.Fatal("the title was evaluated by a shell")
	}
}

func TestOpenAzurePullRequestAlreadyOpen(t *testing.T) {
	repo, _, wtPath, branch := prRepo(t)
	onAzure(t, repo)
	logPath := stubAz(t)
	t.Setenv("STUB_AZ_CREATE", "exists")
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t",
		Provider: ProviderAzureDevOps,
	})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if !pr.Existing || pr.URL != "https://dev.azure.com/acme/My%20Project/_git/repo/pullrequest/7" {
		t.Fatalf("pr = %+v", pr)
	}
	want := "repos\npr\nlist\n--organization=https://dev.azure.com/acme\n--project=My Project\n--repository=repo\n" +
		"--detect=false\n--only-show-errors\n--source-branch=refs/heads/" + branch + "\n--status=active\n--output=json\n" +
		"--target-branch=refs/heads/main\n--\n"
	if calls := readLog(t, logPath); !strings.Contains(calls, want) {
		t.Fatalf("existing request was not looked up by its branches:\n%s", calls)
	}
}

func TestOpenAzurePullRequestWithoutBaseOrBody(t *testing.T) {
	repo, _, wtPath, branch := prRepo(t)
	onAzure(t, repo)
	logPath := stubAz(t)
	if _, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, Title: "t", Provider: ProviderAzureDevOps,
	}); err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	calls := readLog(t, logPath)
	if strings.Contains(calls, "--target-branch") || strings.Contains(calls, "--description") {
		t.Fatalf("no base and no body should leave both to Azure DevOps:\n%s", calls)
	}
}

func TestOpenAzurePullRequestPreconditions(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, repo string, in *PullRequestInput)
		want  error
	}{
		{
			name: "az missing",
			setup: func(t *testing.T, repo string, in *PullRequestInput) {
				onAzure(t, repo)
				pathWithoutGH(t)
				stubGH(t)
			},
			want: ErrAzMissing,
		},
		{
			name: "extension missing",
			setup: func(t *testing.T, repo string, in *PullRequestInput) {
				onAzure(t, repo)
				stubAz(t)
				t.Setenv("STUB_AZ_EXT", "missing")
			},
			want: ErrAzMissing,
		},
		{
			name: "signed out",
			setup: func(t *testing.T, repo string, in *PullRequestInput) {
				onAzure(t, repo)
				stubAz(t)
				t.Setenv("STUB_AZ_AUTH", "fail")
			},
			want: ErrAzAuth,
		},
		{
			name: "remote is not on Azure DevOps",
			setup: func(t *testing.T, repo string, in *PullRequestInput) {
				stubAz(t)
				in.Provider = ProviderAzureDevOps
			},
			want: ErrProviderUnknown,
		},
		{
			name: "repository name az would read as a file",
			setup: func(t *testing.T, repo string, in *PullRequestInput) {
				onAzure(t, repo)
				runGit(t, repo, "remote", "set-url", "origin", "https://dev.azure.com/acme/Proj/_git/@repo")
				stubAz(t)
			},
			want: ErrProviderUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, bare, wtPath, branch := prRepo(t)
			in := PullRequestInput{Repo: repo, Worktree: wtPath, Branch: branch, Title: "t"}
			tc.setup(t, repo, &in)
			_, err := New("").OpenPullRequest(context.Background(), in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if remoteHas(t, bare, branch) {
				t.Fatal("a refused request still pushed the branch")
			}
		})
	}
}

func TestOpenAzurePullRequestErrorsNameTheFix(t *testing.T) {
	repo, _, wtPath, branch := prRepo(t)
	onAzure(t, repo)
	stubAz(t)
	t.Setenv("STUB_AZ_AUTH", "fail")
	_, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, Title: "t",
	})
	msg := err.Error()
	// The reason is az's ERROR line, not the warning before it.
	if !strings.Contains(msg, "az login") || !strings.Contains(msg, "ERROR: Before you can run Azure DevOps commands") ||
		strings.Contains(msg, "WARNING") || strings.Contains(msg, "s3cret") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseAzureRemote(t *testing.T) {
	cases := map[string]azureRepo{
		"https://dev.azure.com/acme/Proj/_git/repo":                      {"https://dev.azure.com/acme", "Proj", "repo"},
		"https://acme@dev.azure.com/acme/My%20Project/_git/My%20Repo":    {"https://dev.azure.com/acme", "My Project", "My Repo"},
		"https://dev.azure.com/acme/_git/Proj":                           {"https://dev.azure.com/acme", "Proj", "Proj"},
		"git@ssh.dev.azure.com:v3/acme/My%20Project/repo":                {"https://dev.azure.com/acme", "My Project", "repo"},
		"ssh://git@ssh.dev.azure.com/v3/acme/Proj/repo":                  {"https://dev.azure.com/acme", "Proj", "repo"},
		"https://acme.visualstudio.com/Proj/_git/repo":                   {"https://acme.visualstudio.com", "Proj", "repo"},
		"https://acme.visualstudio.com/DefaultCollection/Proj/_git/repo": {"https://acme.visualstudio.com", "Proj", "repo"},
		"https://ACME.visualstudio.com/_git/repo":                        {"https://acme.visualstudio.com", "repo", "repo"},
		"acme@vs-ssh.visualstudio.com:v3/acme/Proj/repo":                 {"https://acme.visualstudio.com", "Proj", "repo"},
		"https://tfs.acme.local:8443/tfs/Main/Proj/_git/repo":            {"https://tfs.acme.local:8443/tfs/Main", "Proj", "repo"},
		"http://tfs.acme.local/Main/_git/repo":                           {"http://tfs.acme.local/Main", "repo", "repo"},
		"ssh://tfs.acme.local:22/tfs/Main/Proj/_git/repo":                {"https://tfs.acme.local/tfs/Main", "Proj", "repo"},
	}
	for address, want := range cases {
		got, ok := parseAzureRemote(address)
		if !ok || got != want {
			t.Errorf("parseAzureRemote(%q) = %+v, %v; want %+v", address, got, ok, want)
		}
	}
	for _, address := range []string{
		"https://dev.azure.com/acme/Proj/repo",
		"https://dev.azure.com/acme/Proj/_git/repo/extra",
		"https://dev.azure.com/_git/repo",
		"https://dev.azure.com/a/b/c/_git/repo",
		"git@ssh.dev.azure.com:v2/acme/Proj/repo",
		"git@ssh.dev.azure.com:v3/acme/repo",
		"https://github.com/acme/repo.git",
		"https://git.acme.io/_git/x/y",
		"https://dev.azure.com/acme/Proj%zz/_git/repo",
		"/srv/git/Proj/_git/repo",
		"file:///srv/Main/Proj/_git/repo",
		"",
	} {
		if got, ok := parseAzureRemote(address); ok {
			t.Errorf("parseAzureRemote(%q) = %+v, want not ok", address, got)
		}
	}
	r := azureRepo{Org: "https://dev.azure.com/acme", Project: "My Project", Repo: "a/b"}
	if got := r.webURL(); got != "https://dev.azure.com/acme/My%20Project/_git/a%2Fb" {
		t.Errorf("webURL = %q", got)
	}
}

func TestAzureDescription(t *testing.T) {
	if got := azureDescription("short"); got != "short" {
		t.Errorf("short description changed: %q", got)
	}
	// 😀 is two UTF-16 code units: Azure DevOps counts those, not bytes or runes.
	long := strings.Repeat("😀", 2500)
	got := azureDescription(long)
	if n := len(utf16.Encode([]rune(got))); n > azureDescriptionLimit {
		t.Fatalf("shortened description is %d code units", n)
	}
	if !strings.HasPrefix(got, "😀😀") || !strings.HasSuffix(got, "4000-character limit.)") {
		t.Fatalf("shortened description = %q…%q", got[:8], got[len(got)-30:])
	}
	if exact := strings.Repeat("a", azureDescriptionLimit); azureDescription(exact) != exact {
		t.Error("a description at the limit was shortened")
	}
}

func TestAzureText(t *testing.T) {
	if azureText("@file") != " @file" || azureText("a @b") != "a @b" || azureText("") != "" {
		t.Error("azureText")
	}
	if (azureRepo{Project: "@p", Repo: "r"}).nameProblem() == "" ||
		(azureRepo{Project: "p", Repo: "@r"}).nameProblem() == "" ||
		(azureRepo{Project: "p@x", Repo: "r@y"}).nameProblem() != "" {
		t.Error("nameProblem")
	}
	if azureRef("@x") != "refs/heads/@x" {
		t.Error("azureRef")
	}
}
