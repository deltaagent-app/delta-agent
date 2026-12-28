package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

const forgeToken = "sample-api-credential"

// Wire responses in testdata/forge follow each provider's published schema
// (see its README). The created Gitea reply carries an untrusted link and
// each open list a same-named branch in another fork.
var (
	giteaRepo        = forgeFixture("gitea/repo.json")
	giteaCreated     = forgeFixture("gitea/pull_created.json")
	giteaOpen        = forgeFixture("gitea/pulls_open.json")
	bitbucketRepo    = forgeFixture("bitbucket/repo.json")
	bitbucketCreated = forgeFixture("bitbucket/pullrequest_created.json")
	bitbucketOpen    = forgeFixture("bitbucket/pullrequests_open.json")
)

func forgeFixture(name string) string {
	data, err := os.ReadFile(filepath.Join("testdata", "forge", filepath.FromSlash(name)))
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestForgeBranchRequests(t *testing.T) {
	for _, tc := range []struct {
		host, api, path, web, repo, created, open string
		env                                       map[string]*string
		duplicate                                 int
	}{
		{"git.example", "https://git.example/api/v1", "/api/v1/repos/team/shop/pulls", "https://git.example/team/shop/pulls/14", giteaRepo, giteaCreated, giteaOpen, map[string]*string{"FORGEJO_TOKEN": sp(forgeToken)}, 409},
		{"bitbucket.org", "https://api.bitbucket.org/2.0", "/2.0/repositories/team/shop/pullrequests", "https://bitbucket.org/team/shop/pull-requests/17", bitbucketRepo, bitbucketCreated, bitbucketOpen, map[string]*string{"BITBUCKET_API_TOKEN": sp(forgeToken), "BITBUCKET_EMAIL": sp("test@example.invalid")}, 400},
	} {
		t.Run(tc.host, func(t *testing.T) {
			o, st := newTestOrchestrator(t)
			ctx := context.Background()
			repo := newGitRepo(t)
			bare := filepath.Join(t.TempDir(), "origin.git")
			gitRun(t, repo, "init", "--bare", bare)
			gitRun(t, repo, "branch", "fix")
			gitRun(t, repo, "remote", "add", "origin", "git@"+tc.host+":fork/shop.git")
			gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
			gitRun(t, repo, "remote", "add", "upstream", "https://"+tc.host+"/team/shop.git")
			gitRun(t, repo, "config", "branch.main.remote", "upstream")
			gitRun(t, repo, "config", "branch.fix.remote", "origin")
			project, err := st.CreateProject(ctx, model.Project{Name: "Shop", Path: repo})
			if err != nil {
				t.Fatal(err)
			}
			c := mustCreateConnection(t, o, ConnectionInput{Name: sp("forge"), Kind: sp("api"), URL: sp(tc.api), Env: tc.env, Scope: sp("projects"), Projects: &[]string{project.ID}})
			calls := 0
			o.forgeTransport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if !strings.HasPrefix(r.URL.String(), tc.api+"/") {
					t.Fatalf("request escaped configured API")
				}
				if tc.host == "bitbucket.org" {
					if user, token, ok := r.BasicAuth(); !ok || user != "test@example.invalid" || token != forgeToken {
						t.Error("wrong Bitbucket authorization")
					}
				} else if r.Header.Get("Authorization") != "token "+forgeToken {
					t.Error("wrong Gitea authorization")
				}
				switch calls {
				case 1, 3:
					if r.Method != "GET" || r.URL.Path != tc.path[:strings.LastIndex(tc.path, "/")] {
						t.Errorf("preflight %s %s", r.Method, r.URL.Path)
					}
					io.WriteString(w, tc.repo)
				case 2, 4:
					if r.Method != "POST" || r.URL.Path != tc.path {
						t.Errorf("create %s %s", r.Method, r.URL.Path)
					}
					body, _ := io.ReadAll(r.Body)
					want := `{"base":"trunk","body":"details [connection forge]","head":"fork:fix","title":"Ship [connection forge]"}`
					if tc.host == "bitbucket.org" {
						want = `{"description":"details [connection forge]","destination":{"branch":{"name":"trunk"},"repository":{"full_name":"team/shop"}},"source":{"branch":{"name":"fix"},"repository":{"full_name":"fork/shop"}},"title":"Ship [connection forge]"}`
					}
					if string(body) != want {
						t.Errorf("create body %s", body)
					}
					if calls == 4 {
						http.Error(w, forgeToken, tc.duplicate)
						return
					}
					w.WriteHeader(201)
					io.WriteString(w, tc.created)
				case 5:
					if r.Method != "GET" || r.URL.Path != tc.path || !strings.EqualFold(r.URL.Query().Get("state"), "open") {
						t.Error("missing duplicate lookup")
					}
					io.WriteString(w, tc.open)
				default:
					t.Fatal("unexpected API call")
				}
			})}
			in := BranchPullRequestInput{ProjectID: project.ID, Repo: repo, Branch: "fix", Title: "Ship " + forgeToken, Body: sp("details " + forgeToken)}
			target, err := o.BranchPullRequestTarget(ctx, project.ID, "", repo, "fix", "")
			if err != nil || target.Detected == "" || calls != 0 {
				t.Fatalf("preview = %+v, %v", target, err)
			}
			stale := target.RequestDestination
			stale.TargetRemote = "changed"
			in.Expected = &stale
			if _, err = o.OpenBranchPullRequest(ctx, in); !errors.Is(err, ErrConflict) || calls != 0 {
				t.Fatalf("stale destination: %v", err)
			}
			in.Expected = &target.RequestDestination
			if _, err = o.forgeAPI(ctx, target.RequestDestination, target.Detected, ""); !errors.Is(err, ErrForgeConnection) {
				t.Fatalf("unfiled task accessed connection: %v", err)
			}
			if _, err = o.SetProjectConnection(ctx, project.ID, c.ID, false); err != nil {
				t.Fatal(err)
			}
			in.Provider = string(target.Detected)
			if _, err = o.OpenBranchPullRequest(ctx, in); !errors.Is(err, ErrForgeConnection) || calls != 0 || gitOutput(t, bare, "branch", "--list", "fix") != "" {
				t.Fatalf("opt-out: %v", err)
			}
			if _, err = o.SetProjectConnection(ctx, project.ID, c.ID, true); err != nil {
				t.Fatal(err)
			}
			in.Provider = ""
			for _, existing := range []bool{false, true} {
				pr, err := o.OpenBranchPullRequest(ctx, in)
				if err != nil || pr.URL != tc.web || pr.Existing != existing || pr.Remote != "origin" || pr.Provider != target.Detected {
					t.Fatalf("open=%+v err=%v", pr, err)
				}
			}
			if calls != 5 || !strings.Contains(gitOutput(t, bare, "branch", "--list", "fix"), "fix") {
				t.Fatal("missing API call or push")
			}
		})
	}
}

func TestForgeFailures(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	mustCreateConnection(t, o, ConnectionInput{Name: sp("forge"), Kind: sp("api"), URL: sp("https://forgejo.example"), Env: map[string]*string{"GITEA_TOKEN": sp(forgeToken)}})
	for _, host := range []string{"forgejo.example.invalid", "forgejo.example:8443", "other.example"} {
		address := "https://" + host + "/team/shop"
		if _, err := o.forgeAPI(ctx, worktree.RequestDestination{RemoteURL: address, TargetURL: address}, worktree.ProviderGitea, ""); !errors.Is(err, ErrForgeConnection) {
			t.Errorf("matched %s: %v", host, err)
		}
	}
	for _, code := range []int{200, 302, 500} {
		calls := 0
		o.forgeTransport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Location", "https://other.example/"+forgeToken)
			w.WriteHeader(code)
			io.WriteString(w, forgeToken)
		})}
		addr := "https://forgejo.example/team/shop"
		f, err := o.forgeAPI(ctx, worktree.RequestDestination{RemoteURL: addr, TargetURL: addr}, worktree.ProviderGitea, "")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = f.open(ctx, worktree.PullRequestInput{Branch: "fix"}, "main")
		if calls != 1 || !errors.Is(err, worktree.ErrPRFailed) || strings.Contains(err.Error(), forgeToken) {
			t.Fatalf("status %d: calls %d, err %v", code, calls, err)
		}
	}
}

// A draft, and the open request of a branch into whatever branch.
func TestForgeDraftsAndTheOpenRequest(t *testing.T) {
	for _, tc := range []struct {
		provider                      worktree.Provider
		host, open, web, draft, other string
	}{
		{worktree.ProviderGitea, "git.example", `[{"number":3,"state":"open","title":"[wip] Ship","head":{"ref":"fix","repo":{"full_name":"team/shop"}},"base":{"ref":"release"}}]`,
			"https://git.example/team/shop/pulls/3", `"title":"WIP: Ship"`, "release"},
		{worktree.ProviderBitbucket, "bitbucket.org", `{"values":[{"id":3,"state":"OPEN","draft":true,"source":{"branch":{"name":"fix"},"repository":{"full_name":"team/shop"}},"destination":{"branch":{"name":"release"}}}]}`,
			"https://bitbucket.org/team/shop/pull-requests/3", `"draft":true`, "release"},
	} {
		t.Run(string(tc.provider), func(t *testing.T) {
			var sent string
			f := &forgeAPI{provider: tc.provider, endpoint: "https://api.invalid", repos: worktree.RequestRepos{Host: tc.host, Source: "team/shop", Target: "team/shop"}}
			f.client.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					body, _ := io.ReadAll(r.Body)
					sent = string(body)
					w.WriteHeader(http.StatusCreated)
					io.WriteString(w, `{"number":4,"id":4}`)
					return
				}
				io.WriteString(w, tc.open)
			})}
			if _, existing, err := f.open(t.Context(), worktree.PullRequestInput{Branch: "fix", Title: "Ship", Draft: true}, "main"); err != nil || existing || !strings.Contains(sent, tc.draft) {
				t.Errorf("sent %s, %v", sent, err)
			}
			if _, _, err := f.open(t.Context(), worktree.PullRequestInput{Branch: "fix", Title: "WIP: Ship"}, "main"); err != nil || strings.Contains(sent, `"draft"`) || !strings.Contains(sent, `"title":"WIP: Ship"`) {
				t.Errorf("sent %s, %v", sent, err)
			}
			open, err := f.openOf(t.Context(), "fix")
			if err != nil || open == nil || open.URL != tc.web || open.Base != tc.other || !open.Draft {
				t.Errorf("open %+v, %v", open, err)
			}
			if open, err := f.openOf(t.Context(), "elsewhere"); err != nil || open != nil {
				t.Errorf("another branch: %+v, %v", open, err)
			}
		})
	}
}
