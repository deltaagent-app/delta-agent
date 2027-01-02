//go:build unix

package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

func testRunner(t *testing.T) *Runner {
	t.Helper()
	store := testGuard(t)
	return &Runner{
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		wt:    &worktree.Manager{Root: filepath.Join(t.TempDir(), "worktrees"), Guard: store},
		guard: store,
	}
}

// testGuard is an empty store of recorded repositories.
func testGuard(t *testing.T) *gitguard.Store {
	t.Helper()
	store, err := gitguard.Open(filepath.Join(t.TempDir(), gitguard.Folder))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// call posts req to the runner's handler and returns the status and, for
// an error, its code.
func call(t *testing.T, r *Runner, path string, req any) (int, string) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	var payload struct {
		Error runnerapi.Error `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec.Code, payload.Error.Code
}

func TestFilesWriteStaysInItsRoot(t *testing.T) {
	r := testRunner(t)
	base := t.TempDir()
	root := filepath.Join(base, "work")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	status, _ := call(t, r, runnerapi.PathFilesWrite, runnerapi.FilesWriteRequest{Root: root, Files: []runnerapi.File{
		{Path: ".delta-agent-artifacts/notes.md", Data: []byte("hi")},
	}})
	if status != http.StatusOK {
		t.Fatalf("a nested file: status %d", status)
	}
	if data, err := os.ReadFile(filepath.Join(root, ".delta-agent-artifacts", "notes.md")); err != nil || string(data) != "hi" {
		t.Fatalf("written file = %q, %v", data, err)
	}

	// One bad path refuses the whole batch, before anything is written.
	for _, bad := range []string{"../outside/x", "/etc/passwd", "", "a/../../x"} {
		status, code := call(t, r, runnerapi.PathFilesWrite, runnerapi.FilesWriteRequest{Root: root, Files: []runnerapi.File{
			{Path: "first.txt", Data: []byte("1")},
			{Path: bad, Data: []byte("x")},
		}})
		if status != http.StatusBadRequest || code != runnerapi.CodeOutsideWorkspace {
			t.Fatalf("path %q: status %d code %q", bad, status, code)
		}
		if _, err := os.Stat(filepath.Join(root, "first.txt")); !os.IsNotExist(err) {
			t.Fatalf("path %q: the batch's first file was written before the refusal", bad)
		}
	}

	// Nor to another place in it, where Git's configuration can be.
	if err := errors.Join(
		os.Mkdir(filepath.Join(root, "other"), 0o755),
		os.Symlink("other", filepath.Join(root, "inner")),
		os.Symlink("other/file", filepath.Join(root, "named")),
	); err != nil {
		t.Fatal(err)
	}
	if status, _ := call(t, r, runnerapi.PathFilesWrite, runnerapi.FilesWriteRequest{Root: root, Files: []runnerapi.File{
		{Path: "named", Data: []byte("x")}, {Path: "inner/file", Data: []byte("x")},
	}}); status == http.StatusOK {
		t.Error("a write through a link in the root succeeded")
	}
	if left, err := os.ReadDir(filepath.Join(root, "other")); err != nil || len(left) > 0 {
		t.Errorf("written through a link: %v, %v", left, err)
	}

	// A link inside the root cannot carry a write out of it.
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	status, _ = call(t, r, runnerapi.PathFilesWrite, runnerapi.FilesWriteRequest{Root: root, Files: []runnerapi.File{
		{Path: "link/escaped.txt", Data: []byte("x")},
	}})
	if status == http.StatusOK {
		t.Fatal("a write through a link that leaves the root succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatal("a write through a link landed outside the root")
	}

	// The root itself must be absolute.
	if status, code := call(t, r, runnerapi.PathFilesWrite, runnerapi.FilesWriteRequest{Root: "work"}); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
		t.Fatalf("a relative root: status %d code %q", status, code)
	}
}

func TestFileReadStaysInItsRoot(t *testing.T) {
	r := testRunner(t)
	base := t.TempDir()
	root := filepath.Join(base, "work")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../secret", filepath.Join(base, "secret")} {
		if status, _ := call(t, r, runnerapi.PathFileRead, runnerapi.FileReadRequest{Root: root, Path: bad}); status == http.StatusOK {
			t.Fatalf("read of %q outside the root succeeded", bad)
		}
	}
}

// Only a worktree below this runner's own worktree folder may be removed,
// never the folder itself.
func TestWorktreeRemoveOnlyItsOwn(t *testing.T) {
	r := testRunner(t)
	for _, path := range []string{r.wt.Root, r.wt.Root + "/", filepath.Dir(r.wt.Root), "/home", filepath.Join(r.wt.Root, "..", "other")} {
		status, code := call(t, r, runnerapi.PathWorktreeRemove, runnerapi.WorktreeRemoveRequest{Repo: "/srv/repo", Path: path, Force: true})
		if status != http.StatusBadRequest || code != runnerapi.CodeOutsideWorkspace {
			t.Fatalf("remove %q: status %d code %q", path, status, code)
		}
	}
}

func TestOpenCodeCredential(t *testing.T) {
	r := testRunner(t)
	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "auth.json"), []byte(`{"claude-agent":{"type":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	post := func(req runnerapi.OpenCodeCredentialRequest) (int, runnerapi.OpenCodeCredentialResponse) {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, runnerapi.PathOpenCodeCredential, bytes.NewReader(body)))
		var out runnerapi.OpenCodeCredentialResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, out := post(runnerapi.OpenCodeCredentialRequest{Home: home, Integration: "claude-agent"}); code != http.StatusOK || !out.OK || !out.Stored {
		t.Fatalf("stored = %d, %+v", code, out)
	}
	if code, out := post(runnerapi.OpenCodeCredentialRequest{Home: home, Integration: "mistral"}); code != http.StatusOK || !out.OK || out.Stored {
		t.Fatalf("missing integration = %d, %+v", code, out)
	}
	// Empty home checks the runner's own home (honoring XDG_DATA_HOME).
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	if code, out := post(runnerapi.OpenCodeCredentialRequest{Integration: "claude-agent"}); code != http.StatusOK || !out.OK || !out.Stored {
		t.Fatalf("empty home = %d, %+v", code, out)
	}
	// Reject relative home or empty integration.
	if status, code := call(t, r, runnerapi.PathOpenCodeCredential, runnerapi.OpenCodeCredentialRequest{Home: "rel", Integration: "claude-agent"}); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
		t.Fatalf("relative home = %d, %q", status, code)
	}
	if status, code := call(t, r, runnerapi.PathOpenCodeCredential, runnerapi.OpenCodeCredentialRequest{Home: home, Integration: " "}); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
		t.Fatalf("empty integration = %d, %q", status, code)
	}
}
