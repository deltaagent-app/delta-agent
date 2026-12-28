package worktree

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// repoWithRemote is a repository whose origin has the given address. Nothing
// is pushed; the lookups only read the address.
func repoWithRemote(t *testing.T, address string) string {
	t.Helper()
	repo := newTestRepo(t)
	runGit(t, repo, "remote", "add", "origin", address)
	return repo
}

var lookupSince = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func TestFindRequestGitHubPrefersTheOpenOne(t *testing.T) {
	repo := repoWithRemote(t, "https://github.com/acme/shop.git")
	callsDir := stubStatusCLI(t, "gh", [][2]string{{"pr\\ list*", `[
	  {"url":"https://github.com/acme/shop/pull/3","state":"CLOSED","createdAt":"2026-11-02T10:00:00Z","headRefName":"feature/cart"},
	  {"url":"https://github.com/acme/shop/pull/8","state":"OPEN","createdAt":"2026-11-20T10:00:00Z","headRefName":"feature/cart"},
	  {"url":"https://github.com/fork/shop/pull/9","state":"OPEN","createdAt":"2026-11-21T10:00:00Z","headRefName":"other"}
	]`}})
	found, err := FindRequest(context.Background(), repo, "feature/cart", lookupSince)
	if err != nil {
		t.Fatalf("FindRequest: %v", err)
	}
	if found == nil || found.URL != "https://github.com/acme/shop/pull/8" || found.State != "open" ||
		found.Provider != ProviderGitHub || found.Remote != "origin" || found.Branch != "feature/cart" {
		t.Fatalf("found = %+v", found)
	}
	calls := readCalls(t, callsDir)
	if !strings.Contains(calls, "pr\nlist\n--head=feature/cart\n--state=all\n") {
		t.Fatalf("gh calls:\n%s", calls)
	}
}

func TestFindRequestSkipsAMergedRequestOlderThanTheTask(t *testing.T) {
	repo := repoWithRemote(t, "git@github.com:acme/shop.git")
	stubStatusCLI(t, "gh", [][2]string{{"pr\\ list*", `[
	  {"url":"https://github.com/acme/shop/pull/2","state":"MERGED","createdAt":"2026-10-01T10:00:00Z","headRefName":"feature/cart"}
	]`}})
	found, err := FindRequest(context.Background(), repo, "feature/cart", lookupSince)
	if err != nil || found != nil {
		t.Fatalf("FindRequest = %+v, %v; want none", found, err)
	}
	// Merged after the task began: found.
	stubStatusCLI(t, "gh", [][2]string{{"pr\\ list*", `[
	  {"url":"https://github.com/acme/shop/pull/4","state":"MERGED","createdAt":"2026-11-03T10:00:00Z","headRefName":"feature/cart"}
	]`}})
	found, err = FindRequest(context.Background(), repo, "feature/cart", lookupSince)
	if err != nil || found == nil || found.URL != "https://github.com/acme/shop/pull/4" || found.State != "merged" {
		t.Fatalf("FindRequest = %+v, %v; want the merged one", found, err)
	}
}

func TestFindRequestGitLab(t *testing.T) {
	repo := repoWithRemote(t, "https://gitlab.example.com/acme/shop.git")
	callsDir := stubStatusCLI(t, "glab", [][2]string{{"mr\\ list*", `[
	  {"iid":12,"state":"opened","web_url":"https://gitlab.example.com/acme/shop/-/merge_requests/12","created_at":"2026-11-20T10:00:00.000Z","source_branch":"feature/cart"}
	]`}})
	found, err := FindRequest(context.Background(), repo, "feature/cart", lookupSince)
	if err != nil || found == nil || found.URL != "https://gitlab.example.com/acme/shop/-/merge_requests/12" ||
		found.Provider != ProviderGitLab {
		t.Fatalf("FindRequest = %+v, %v", found, err)
	}
	if calls := readCalls(t, callsDir); !strings.Contains(calls, "--source-branch=feature/cart\n--all\n") {
		t.Fatalf("glab calls:\n%s", calls)
	}
}

func TestFindRequestAzureDevOps(t *testing.T) {
	repo := repoWithRemote(t, "https://dev.azure.com/acme/Shop/_git/api")
	callsDir := stubStatusCLI(t, "az", [][2]string{{"repos\\ pr\\ list*", `WARNING: preview
	[{"pullRequestId":31,"status":"active","creationDate":"2026-11-20T10:00:00.123Z",
	  "repository":{"webUrl":"https://dev.azure.com/acme/Shop/_git/api"}}]`}})
	found, err := FindRequest(context.Background(), repo, "feature/log", lookupSince)
	if err != nil || found == nil || found.URL != "https://dev.azure.com/acme/Shop/_git/api/pullrequest/31" ||
		found.Provider != ProviderAzureDevOps || found.State != "open" {
		t.Fatalf("FindRequest = %+v, %v", found, err)
	}
	calls := readCalls(t, callsDir)
	if !strings.Contains(calls, "--source-branch=refs/heads/feature/log\n--status=all\n") ||
		!strings.Contains(calls, "--organization=https://dev.azure.com/acme\n") {
		t.Fatalf("az calls:\n%s", calls)
	}
}

func TestFindRequestWithoutAProviderToAsk(t *testing.T) {
	ctx := context.Background()
	if _, err := FindRequest(ctx, newTestRepo(t), "feature/cart", lookupSince); !errors.Is(err, ErrNoRequestLookup) {
		t.Fatalf("no remote: %v", err)
	}
	local := repoWithRemote(t, t.TempDir())
	if _, err := FindRequest(ctx, local, "feature/cart", lookupSince); !errors.Is(err, ErrNoRequestLookup) {
		t.Fatalf("local remote: %v", err)
	}
	pathWithoutGH(t)
	gh := repoWithRemote(t, "https://github.com/acme/shop.git")
	if _, err := FindRequest(ctx, gh, "feature/cart", lookupSince); !errors.Is(err, ErrNoRequestLookup) {
		t.Fatalf("gh missing: %v", err)
	}
}

func TestFindRequestReportsAFailingCLI(t *testing.T) {
	repo := repoWithRemote(t, "https://github.com/acme/shop.git")
	stubStatusCLI(t, "gh", nil)
	t.Setenv("STUB_EXIT", "4")
	t.Setenv("STUB_STDERR", "To get started with GitHub CLI, please run: gh auth login")
	_, err := FindRequest(context.Background(), repo, "feature/cart", lookupSince)
	if !errors.Is(err, ErrRequestStatus) || errors.Is(err, ErrNoRequestLookup) {
		t.Fatalf("FindRequest = %v", err)
	}
}
