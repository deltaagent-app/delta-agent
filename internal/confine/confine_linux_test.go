package confine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// limited is a shell with script, in the place of git, that may write in write.
func limited(t *testing.T, l Limits, script string) (string, error) {
	t.Helper()
	if !Available() {
		t.Skip("the kernel has no Landlock")
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	if err := Git(cmd, l, 0); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func folders(t *testing.T) (in, out string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in, out = filepath.Join(root, "in"), filepath.Join(root, "out")
	for _, err := range []error{os.Mkdir(in, 0o755), os.Mkdir(out, 0o755), os.WriteFile(filepath.Join(out, "kept"), []byte("kept"), 0o644)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return in, out
}

func TestLimit(t *testing.T) {
	in, out := folders(t)
	for _, script := range []string{
		"echo x > " + out + "/new", "echo x >> " + out + "/kept", ": > " + out + "/kept", "rm " + out + "/kept",
		"mkdir " + out + "/dir", "ln -s x " + out + "/link", "ln " + out + "/kept " + in + "/hard", "mv " + out + "/kept " + in + "/moved",
		"ln -s " + out + " " + in + "/to; echo x > " + in + "/to/new",
	} {
		if said, err := limited(t, Limits{Write: []string{in}}, script); err == nil {
			t.Errorf("%s: %s", script, said)
		}
	}
	entries, _ := os.ReadDir(out)
	if b, _ := os.ReadFile(filepath.Join(out, "kept")); len(entries) != 1 || string(b) != "kept" {
		t.Errorf("the folder outside has %v, %q", entries, b)
	}
	if said, err := limited(t, Limits{Write: []string{in, in + "/gone"}},
		"mkdir -p "+in+"/a/b && echo x > "+in+"/a/f && mv "+in+"/a/f "+in+"/a/b/f && cat "+out+"/kept >/dev/null"); err != nil {
		t.Errorf("inside: %v %s", err, said)
	}
}

// The agent can put a link in a path after the server looked at it.
func TestLimitThroughALink(t *testing.T) {
	in, out := folders(t)
	link := filepath.Join(in, "link")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	if said, err := limited(t, Limits{Write: []string{link}}, "echo it-runs"); err == nil || strings.Contains(said, "it-runs") {
		t.Errorf("started with a link as its folder: %s", said)
	}
}

func TestExitCodes(t *testing.T) {
	in, _ := folders(t)
	for script, want := range map[string]int{"exit 0": 0, "exit 3": 3, "kill -TERM $$": 128 + 15} {
		for _, parent := range []bool{false, true} {
			_, err := limited(t, Limits{Write: []string{in}}, script)
			if parent {
				// The stand-ins' options would go before the script.
				_, err = limited(t, Limits{Write: []string{in}, Outside: []Outside{{Kind: SSH, Program: "ssh", StandIn: in + "/ssh"}}}, script)
			}
			var exit *exec.ExitError
			got := 0
			if errors.As(err, &exit) {
				if got = exit.ExitCode(); got < 0 {
					got = 128 + 15 // it ended by the signal itself
				}
			}
			if got != want {
				t.Errorf("%s, with a parent %v: %d, want %d", script, parent, got, want)
			}
		}
	}
}
