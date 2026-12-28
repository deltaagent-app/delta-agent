package scratchpad

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSession = "3054167c-1cd9-4aac-88e3-427fc1e6255f"

func testCleaner(t *testing.T) (Cleaner, string, string) {
	t.Helper()
	temp := t.TempDir()
	repo := t.TempDir()
	c := Cleaner{TempRoot: temp, ProcRoot: t.TempDir(), UID: os.Getuid()}
	dir, err := c.directory(repo, testSession)
	if err != nil {
		t.Fatal(err)
	}
	return c, repo, dir
}

func makeScratchpad(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "scratchpad", "render"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scratchpad", "render", "frame.mov"), []byte("1234567"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDirectoryUsesClaudeProjectSlug(t *testing.T) {
	c := Cleaner{TempRoot: "/tmp", UID: 1000}
	got, err := c.directory("/home/user/dev/shop", testSession)
	if err != nil {
		t.Fatal(err)
	}
	want := "/tmp/claude-1000/-home-user-dev-shop/" + testSession
	if got != want {
		t.Fatalf("directory = %q, want %q", got, want)
	}
}

func TestDirectoryRejectsNonCanonicalSessionID(t *testing.T) {
	c := DefaultCleaner()
	for _, id := range []string{"", "../escape", strings.ToUpper(testSession), testSession + "/../other"} {
		if _, err := c.directory("/tmp/repo", id); err == nil {
			t.Errorf("directory accepted %q", id)
		}
	}
}

func TestCleanRemovesScratchpadAndReportsSize(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	makeScratchpad(t, dir)
	result, err := c.Clean(context.Background(), Request{Workdir: repo, RepoPath: repo, SessionID: testSession})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCleaned || result.BytesFreed != 7 {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratchpad still exists: %v", err)
	}
}

func TestCleanDoesNotFollowSymlinks(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	result, err := c.Clean(context.Background(), Request{Workdir: repo, RepoPath: repo, SessionID: testSession})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusError || !errors.Is(result.Err, ErrUnsafePath) {
		t.Fatalf("result = %+v, want unsafe path", result)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("symlink target was touched: %v", err)
	}
}

func TestCleanKeepsReferencedScratchpad(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	makeScratchpad(t, dir)
	script := filepath.Join(repo, "tools", "build.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("SCRATCH = "+dir+"/scratchpad/render\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := c.Clean(context.Background(), Request{Workdir: repo, RepoPath: repo, SessionID: testSession})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusError || !strings.Contains(result.Err.Error(), "referenced") {
		t.Fatalf("result = %+v, want reference refusal", result)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("referenced scratchpad was removed: %v", err)
	}
}

func TestCleanScansReferenceInLargeTextFile(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	makeScratchpad(t, dir)
	data := strings.Repeat("a", 3<<20) + dir + "/render.mov"
	if err := os.WriteFile(filepath.Join(repo, "large.txt"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := c.Clean(context.Background(), Request{Workdir: repo, RepoPath: repo, SessionID: testSession})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusError || !strings.Contains(result.Err.Error(), "referenced") {
		t.Fatalf("result = %+v, want reference refusal", result)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("scratchpad was removed after an incomplete scan: %v", err)
	}
}

func TestReferenceScanDoesNotCountBinaryFilesTowardBudget(t *testing.T) {
	repo := t.TempDir()
	binary := make([]byte, 1<<20)
	if err := os.WriteFile(filepath.Join(repo, "media.bin"), binary, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("plain text"), 0o644); err != nil {
		t.Fatal(err)
	}
	referenced, err := hasReferenceWithLimits(context.Background(), repo, "/tmp/scratch", 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	if referenced {
		t.Fatal("binary fixture was treated as a text reference")
	}
}

func TestReferenceScanFailsClosedWhenTextBudgetIsExceeded(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte(strings.Repeat("a", 17)), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := hasReferenceWithLimits(context.Background(), repo, "/tmp/scratch", 10, 16)
	if !errors.Is(err, ErrReferenceScanIncomplete) {
		t.Fatalf("error = %v, want incomplete scan", err)
	}
}

func TestReferenceScanFindsNeedleAcrossReadBoundary(t *testing.T) {
	repo := t.TempDir()
	needle := "/tmp/claude-1000/project/session"
	data := strings.Repeat("a", referenceSniffBytes-5) + needle
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	referenced, err := hasReference(context.Background(), repo, needle)
	if err != nil || !referenced {
		t.Fatalf("referenced = %t, err = %v", referenced, err)
	}
}

func TestCleanReportsMissingScratchpad(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, _ := testCleaner(t)
	result, err := c.Clean(context.Background(), Request{Workdir: repo, RepoPath: repo, SessionID: testSession})
	if err != nil || result.Status != StatusMissing {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}
