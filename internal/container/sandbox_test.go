//go:build unix

package container

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A container whose agent sandboxes its commands gets the sandbox seccomp
// profile and an unmasked /proc, in each engine's own syntax, after the
// options that drop every privilege; a rootless Docker's, whose agent is
// the container's root, also keeps CAP_SETFCAP so bubblewrap can map that
// root. Any other container keeps the engine's defaults.
func TestRunOptionsNestedSandbox(t *testing.T) {
	for _, tc := range []struct {
		rt      Runtime
		unmask  string
		setfcap bool
	}{
		{Runtime{Name: Docker, Binary: "/usr/bin/docker"}, "systempaths=unconfined", false},
		{Runtime{Name: Docker, Binary: "/usr/bin/docker", Rootless: true}, "systempaths=unconfined", true},
		{Runtime{Name: Podman, Binary: "/usr/bin/podman", Rootless: true}, "unmask=ALL", false},
		{Runtime{Name: Podman, Binary: "/usr/bin/podman"}, "unmask=ALL", false},
	} {
		s := spec()
		s.SandboxProfile = "/data/container/" + SandboxProfileName
		got, err := RunOptions(tc.rt, s)
		if err != nil {
			t.Fatal(err)
		}
		line := strings.Join(got, " ")
		want := "--security-opt no-new-privileges --cap-drop ALL " +
			"--security-opt seccomp=/data/container/" + SandboxProfileName + " --security-opt " + tc.unmask
		if tc.setfcap {
			want += " --cap-add SETFCAP"
		}
		if !strings.Contains(line, want) {
			t.Errorf("%s (rootless %v) options = %s\nwant them to contain %s", tc.rt.Name, tc.rt.Rootless, line, want)
		}
		if !tc.setfcap && strings.Contains(line, "--cap-add") {
			t.Errorf("%s (rootless %v) options add a capability: %s", tc.rt.Name, tc.rt.Rootless, line)
		}

		plain, err := RunOptions(tc.rt, spec())
		if err != nil {
			t.Fatal(err)
		}
		if l := strings.Join(plain, " "); strings.Contains(l, "seccomp=") || strings.Contains(l, tc.unmask) || strings.Contains(l, "--cap-add") {
			t.Errorf("%s options without a sandbox relax the container: %s", tc.rt.Name, l)
		}
	}

	s := spec()
	s.SandboxProfile = "relative.json"
	if _, err := RunOptions(Runtime{Name: Docker}, s); err == nil {
		t.Error("a relative seccomp profile was accepted")
	}
}

// The profile allows what bubblewrap needs and keeps refusing what the
// engines' defaults refuse an unprivileged container without a capability.
func TestSandboxSeccompProfile(t *testing.T) {
	var p struct {
		DefaultAction string `json:"defaultAction"`
		Syscalls      []struct {
			Names    []string `json:"names"`
			Action   string   `json:"action"`
			ErrnoRet *uint    `json:"errnoRet"`
		} `json:"syscalls"`
	}
	if err := json.Unmarshal(SandboxSeccompProfile(), &p); err != nil {
		t.Fatalf("profile is not JSON: %v", err)
	}
	if p.DefaultAction != "SCMP_ACT_ALLOW" {
		t.Fatalf("defaultAction = %q", p.DefaultAction)
	}
	denied := map[string]bool{}
	for _, rule := range p.Syscalls {
		if rule.Action != "SCMP_ACT_ERRNO" || rule.ErrnoRet == nil || *rule.ErrnoRet != 1 {
			t.Errorf("rule %v: action %q errno %v, want SCMP_ACT_ERRNO with EPERM", rule.Names, rule.Action, rule.ErrnoRet)
		}
		for _, n := range rule.Names {
			if denied[n] {
				t.Errorf("%s listed twice", n)
			}
			denied[n] = true
		}
	}
	for _, need := range []string{"unshare", "clone", "clone3", "setns", "mount", "umount2", "pivot_root", "chroot",
		"seccomp", "prctl", "landlock_create_ruleset", "landlock_add_rule", "landlock_restrict_self", "ptrace"} {
		if denied[need] {
			t.Errorf("%s is denied; bubblewrap or the CLIs' own sandboxes need it", need)
		}
	}
	for _, keep := range []string{"add_key", "keyctl", "request_key", "bpf", "perf_event_open", "userfaultfd",
		"io_uring_setup", "io_uring_enter", "io_uring_register", "open_by_handle_at", "name_to_handle_at",
		"kexec_load", "init_module", "finit_module"} {
		if !denied[keep] {
			t.Errorf("%s is allowed; the engines' default profiles refuse it", keep)
		}
	}
}

// The profile is written once, 0644 so a rootful engine's client reads it,
// and rewritten when it differs.
func TestWriteSandboxProfile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "container")
	path, err := WriteSandboxProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, SandboxProfileName) {
		t.Fatalf("path = %s", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(SandboxSeccompProfile()) {
		t.Fatalf("profile = %q, %v", got, err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Errorf("folder mode = %04o, want 0700", info.Mode().Perm())
	}
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSandboxProfile(dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(SandboxSeccompProfile()) {
		t.Errorf("a changed profile was not rewritten: %q", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("folder holds %d entries, want only the profile", len(entries))
	}
}

// The probe checks for both of Claude Code's tools before it runs
// bubblewrap with the namespaces and /proc Claude Code's sandbox uses.
func TestSandboxProbe(t *testing.T) {
	argv := SandboxProbe()
	if len(argv) != 3 || argv[0] != "/bin/sh" || argv[1] != "-c" {
		t.Fatalf("probe = %q", argv)
	}
	for _, want := range []string{"bwrap socat", "--unshare-all", "--proc /proc"} {
		if !strings.Contains(argv[2], want) {
			t.Errorf("probe script lacks %q:\n%s", want, argv[2])
		}
	}
	if !slices.Contains(strings.Fields(BuiltinDockerfile()), "bubblewrap") ||
		!slices.Contains(strings.Fields(BuiltinDockerfile()), "socat") {
		t.Error("the built-in image does not install bubblewrap and socat")
	}
}

// Delta Agent's own image starts with the same profile, which its compose file
// reads from beside it.
func TestDeployedSandboxProfile(t *testing.T) {
	got, err := os.ReadFile(filepath.Join("..", "..", "deploy", SandboxProfileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(SandboxSeccompProfile()) {
		t.Error("deploy/sandbox-seccomp.json differs from internal/container/sandbox-seccomp.json: copy it there")
	}
}

func TestNoEngineNamesWhatToInstall(t *testing.T) {
	oldOS, oldLook := hostOS, lookPath
	t.Cleanup(func() { hostOS, lookPath = oldOS, oldLook })
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	for _, tc := range []struct{ os, own, want string }{
		{"linux", "", "install Docker or Podman"}, {"darwin", "", "Docker Desktop or Podman"}, {"linux", "1", "bubblewrap"},
	} {
		hostOS = tc.os
		t.Setenv("DELTA_AGENT_IN_CONTAINER", tc.own)
		if _, err := Find(context.Background(), ""); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
