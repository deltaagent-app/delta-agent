//go:build unix

package gitguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/confine"
)

// Git LFS keeps its files in the Git folder and is started by git itself.
func TestLiveLFS(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs is not installed")
	}
	for _, place := range []string{"", "lfs", "lfs/objects", "lfs/tmp"} {
		t.Run("link at "+place, func(t *testing.T) {
			p, s := newPlanting(t)
			global := filepath.Join(filepath.Dir(p.out), "gitconfig")
			write(t, global, "[user]\n\tname = A\n\temail = a@example.com\n[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n"+
				"\tsmudge = git-lfs smudge -- %f\n\tprocess = git-lfs filter-process\n\trequired = true\n", 0o644)
			t.Setenv("GIT_CONFIG_GLOBAL", global)
			write(t, filepath.Join(p.tree, ".gitattributes"), "*.bin filter=lfs\n", 0o644)
			write(t, filepath.Join(p.tree, "x.bin"), "large\n", 0o644)
			if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
				t.Fatal(err)
			}
			if place != "" {
				p.link(filepath.Join(p.common, place), "dir", false)
			}
			before := p.outside()
			out, err := guarded(t, p.tree, "add", ".gitattributes", "x.bin")
			if p.outside() != before {
				t.Errorf("git add (%v) changed the folder outside:\n%s", err, p.outside())
			}
			if place != "" {
				if confine.Available() && err == nil {
					t.Errorf("git add = %s, want an error", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("git add: %v %s", err, out)
			}
			if got := run(t, p.tree, "cat-file", "blob", ":x.bin"); !strings.Contains(got, "git-lfs") {
				t.Errorf("x.bin is stored as %q", got)
			}
			if err := os.Remove(filepath.Join(p.tree, "x.bin")); err != nil {
				t.Fatal(err)
			}
			if out, err := guarded(t, p.tree, "checkout", "--", "x.bin"); err != nil {
				t.Fatalf("git checkout: %v %s", err, out)
			}
			if b, _ := os.ReadFile(filepath.Join(p.tree, "x.bin")); string(b) != "large\n" {
				t.Errorf("x.bin came back as %q", b)
			}
		})
	}
}
