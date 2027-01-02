package agentproc

import (
	"context"
	"path/filepath"
)

// OOMEvents are counts of a cgroup's memory.events.
type OOMEvents struct {
	// Limit counts how often the cgroup's own limit left no memory to give, and
	// Kills the processes in it that the kernel ended for want of memory, its
	// own or the machine's.
	Limit, Kills int64
}

// WatchOOM tells seen about the OOM events of the cgroup named unit at path,
// each time they change, until that cgroup is gone or ctx ends. systemd removes
// a scope's cgroup once the last process has left, and its counts with it, so
// they have to be read while the kernel is ending the processes.
func WatchOOM(ctx context.Context, cgroupRoot, unit, path string, seen func(OOMEvents)) error {
	dir, err := scopeDir(cgroupRoot, unit, path)
	if err != nil {
		return err
	}
	last := OOMEvents{}
	return watchCounts(ctx, filepath.Join(dir, "memory.events"), func(counts map[string]int64) {
		if now := (OOMEvents{Limit: counts["oom"], Kills: counts["oom_kill"]}); now != last {
			last = now
			seen(now)
		}
	})
}
