//go:build unix

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every reason bubblewrap cannot be used for is told apart, since each has a
// remedy of its own.
func TestBubblewrapSaysWhatIsWrong(t *testing.T) {
	old := sysctlRoot
	t.Cleanup(func() { sysctlRoot = old })
	blocked := "echo 'bwrap: setting up uid map: Permission denied' >&2; exit 1"
	for _, tc := range []struct {
		name, version, start string
		sysctl, value        string
		kind, says           string
	}{
		{name: "works", version: "bubblewrap 0.8.0", start: "exit 0"},
		{name: "old", version: "bubblewrap 0.6.1", start: "exit 0", kind: BwrapOld, says: "0.6.1"},
		{name: "no version", version: "hello", start: "exit 0", kind: BwrapOld},
		{name: "apparmor", version: "bubblewrap 0.9.0", start: blocked, sysctl: "kernel/apparmor_restrict_unprivileged_userns", value: "1", kind: BwrapAppArmor, says: "uid map"},
		{name: "kernel switch", version: "bubblewrap 0.9.0", start: blocked, sysctl: "kernel/unprivileged_userns_clone", value: "0", kind: BwrapKernel},
		{name: "no namespaces", version: "bubblewrap 0.9.0", start: blocked, sysctl: "user/max_user_namespaces", value: "0", kind: BwrapKernel},
		{name: "unknown", version: "bubblewrap 0.9.0", start: blocked, sysctl: "kernel/apparmor_restrict_unprivileged_userns", value: "0", kind: BwrapFailed, says: "uid map"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sysctlRoot = t.TempDir() + "/"
			if tc.sysctl != "" {
				writeTool(t, sysctlRoot+tc.sysctl, tc.value+"\n")
			}
			bin := writeTool(t, filepath.Join(t.TempDir(), "bwrap"),
				"#!/bin/sh\nif [ \"$1\" = --version ]; then echo '"+tc.version+"'; exit 0; fi\n"+tc.start+"\n")
			path, err := Bubblewrap(context.Background(), bin)
			if tc.kind == "" {
				if err != nil || path != bin {
					t.Fatalf("%q, %v", path, err)
				}
				return
			}
			if got := AppArmorRestricts(); got != (tc.name == "apparmor") {
				t.Errorf("AppArmorRestricts = %v", got)
			}
			var u *Unusable
			if !errors.As(err, &u) || u.Kind != tc.kind || !strings.Contains(u.Error(), tc.says) || u.Remedy() == "" {
				t.Fatalf("%v, want %s", err, tc.kind)
			}
		})
	}
	// In Delta Agent's own image the container's settings come first, also on a
	// host whose AppArmor limits user namespaces.
	sysctlRoot = t.TempDir() + "/"
	t.Setenv("DELTA_AGENT_IN_CONTAINER", "1")
	for _, apparmor := range []string{"0", "1"} {
		file := filepath.Join(sysctlRoot, "kernel", "apparmor_restrict_unprivileged_userns")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(apparmor), 0o644); err != nil {
			t.Fatal(err)
		}
		var u *Unusable
		if err := error(blockedBy(errors.New("bwrap: Can't mount proc"))); !errors.As(err, &u) || u.Kind != BwrapContainer ||
			!strings.Contains(u.Remedy(), "compose.sandbox.yaml") {
			t.Errorf("in the image: %v", err)
		}
	}
	var u *Unusable
	if _, err := Bubblewrap(context.Background(), filepath.Join(t.TempDir(), "none")); !errors.As(err, &u) || u.Kind != BwrapMissing {
		t.Errorf("without bwrap: %v", err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Skip("no /proc/sys here")
	}
}
