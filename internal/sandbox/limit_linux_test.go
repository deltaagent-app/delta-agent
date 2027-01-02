package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The launcher starts no box outside the scope it was given, nor in one
// without a limit.
func TestHoldTo(t *testing.T) {
	const unit = "delta-agent-mcp-0123456789abcdef.scope"
	for name, c := range map[string]struct {
		cgroup, max, missing string
		join                 bool
		wrong                string
	}{
		"in its scope":     {cgroup: "0::/tasks/" + unit, max: "1048576"},
		"joins its cgroup": {cgroup: "0::/tasks/" + unit, max: "1048576", join: true},
		"in another":       {cgroup: "0::/tasks/other.scope", max: "1048576", wrong: "not in"},
		"no cgroup v2":     {cgroup: "4:memory:/tasks/" + unit, max: "1048576", wrong: "not in"},
		"no limit":         {cgroup: "0::/tasks/" + unit, max: "max", wrong: "has none"},
		"no controller":    {cgroup: "0::/tasks/" + unit, max: "1048576", missing: "memory.max", wrong: "memory.max"},
		"no group kill":    {cgroup: "0::/tasks/" + unit, max: "1048576", missing: "memory.oom.group", wrong: "memory.oom.group"},
		"cannot join":      {cgroup: "0::/tasks/" + unit, max: "1048576", join: true, missing: "cgroup.procs", wrong: "cgroup.procs"},
	} {
		t.Run(name, func(t *testing.T) {
			proc, root := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "tasks", unit)
			for path, text := range map[string]string{
				filepath.Join(proc, "self", "cgroup"):        c.cgroup + "\n",
				filepath.Join(proc, "self", "oom_score_adj"): "0",
				filepath.Join(dir, "memory.max"):             c.max + "\n",
				filepath.Join(dir, "memory.oom.group"):       "0",
				filepath.Join(dir, "cgroup.procs"):           "",
			} {
				if filepath.Base(path) == c.missing {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			l := Limit{Unit: unit, OOMScoreAdjust: 500}
			if c.join {
				l.Join = dir
			}
			var report bytes.Buffer
			err := holdTo(l, proc, root, &report)
			if c.wrong != "" {
				if err == nil || !strings.Contains(err.Error(), c.wrong) || report.Len() > 0 {
					t.Fatalf("holdTo = %v, reported %q; want an error about %s", err, report.String(), c.wrong)
				}
				return
			}
			if err != nil || report.String() != c.cgroup+"\n" {
				t.Fatalf("holdTo = %v, reported %q", err, report.String())
			}
			want := map[string]string{filepath.Join(dir, "memory.oom.group"): "1", filepath.Join(proc, "self", "oom_score_adj"): "500"}
			if c.join {
				want[filepath.Join(dir, "cgroup.procs")] = strconv.Itoa(os.Getpid())
			}
			for path, text := range want {
				if got, _ := os.ReadFile(path); string(got) != text {
					t.Errorf("%s = %q, want %q", path, got, text)
				}
			}
		})
	}
}
