package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// holdTo makes sure that this process, and so the box it becomes, is in the
// cgroup of l with a memory limit, and reports that cgroup. At the limit the
// kernel ends everything in it at once: what is left of a program that lost one
// process would answer nobody. proc and root are the proc and cgroup v2 mounts.
func holdTo(l Limit, proc, root string, report io.Writer) error {
	if l.Join != "" {
		if err := writeCgroup(filepath.Join(l.Join, "cgroup.procs"), strconv.Itoa(os.Getpid())); err != nil {
			return err
		}
	}
	raw, err := os.ReadFile(filepath.Join(proc, "self", "cgroup"))
	if err != nil {
		return err
	}
	path := ""
	for line := range strings.Lines(string(raw)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			path = p
		}
	}
	if l.Unit == "" || filepath.Base(path) != l.Unit {
		return fmt.Errorf("this process is in the cgroup %q and not in %q", path, l.Unit)
	}
	dir := filepath.Join(root, path)
	limit, err := os.ReadFile(filepath.Join(dir, "memory.max"))
	if err != nil {
		return err
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(string(limit)), 10, 64); err != nil || n <= 0 {
		return errors.New("the cgroup has none")
	}
	if err := writeCgroup(filepath.Join(dir, "memory.oom.group"), "1"); err != nil {
		return err
	}
	// A rank that cannot be set leaves the limit as it is.
	_ = writeCgroup(filepath.Join(proc, "self", "oom_score_adj"), strconv.Itoa(l.OOMScoreAdjust))
	_, err = fmt.Fprintf(report, "0::%s\n", path)
	return err
}

// writeCgroup writes a file of the kernel's, which has to be there.
func writeCgroup(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	return errors.Join(err, f.Close())
}
