package agentproc

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Unlimited is a ScopeMemory limit of "max": the cgroup has none.
const Unlimited = int64(math.MaxInt64)

// ScopeMemory is one reading of the memory cgroup that bounds a run: its
// systemd scope, or a cgroup of Delta Agent's own with the scope's name.
type ScopeMemory struct {
	// Path is the cgroup below the cgroup2 mount.
	Path string
	// Current, High and Max are memory.current, memory.high and memory.max
	// in bytes; a limit of "max" is Unlimited.
	Current, High, Max int64
	// HighEvents and OOMKills are memory.events' high (how often a process
	// was throttled and made to reclaim) and oom_kill counts.
	HighEvents, OOMKills int64
	// StalledMicros is the total of memory.pressure's "some" line: how long
	// at least one process has waited for memory, in microseconds since the
	// cgroup was made. -1 on a kernel without pressure information.
	StalledMicros int64
}

// LookScope reads the memory cgroup named unit (a run's
// delta-agent-task-….scope) under the cgroup2 mount at cgroupRoot: at path,
// where an earlier look found it, or else as the cgroup of one of pids. ok
// is false when neither leads to a cgroup of that name that can be read.
func LookScope(root, cgroupRoot, unit, path string, pids []int) (m ScopeMemory, ok bool) {
	if path != "" {
		if m, err := readScope(cgroupRoot, unit, path); err == nil {
			return m, true
		}
	}
	for _, pid := range pids {
		if m, err := readScope(cgroupRoot, unit, cgroupOf(root, pid)); err == nil {
			return m, true
		}
	}
	return ScopeMemory{}, false
}

// LiftMemoryHigh removes the memory.high of the cgroup named unit at path,
// so that memory.max alone bounds it. It signals nothing, and changes no
// cgroup but a run's own.
func LiftMemoryHigh(cgroupRoot, unit, path string) error {
	dir, err := scopeDir(cgroupRoot, unit, path)
	if err != nil {
		return err
	}
	// O_WRONLY without O_CREATE: a cgroup that ended meanwhile is an error.
	f, err := os.OpenFile(filepath.Join(dir, "memory.high"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString("max")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// scopeDir is the folder of the cgroup named unit at path. Both must name a
// run's scope, or that of an MCP server's program, so that neither a wrong path
// nor a pid reused by another process leads to any other cgroup.
func scopeDir(cgroupRoot, unit, path string) (string, error) {
	ours := strings.HasPrefix(unit, "delta-agent-task-") || strings.HasPrefix(unit, "delta-agent-mcp-")
	if !ours || !strings.HasSuffix(unit, ".scope") || strings.Contains(unit, "/") {
		return "", fmt.Errorf("%q is not a run's scope", unit)
	}
	clean := filepath.Clean("/" + path)
	if filepath.Base(clean) != unit {
		return "", fmt.Errorf("cgroup %q is not %s", path, unit)
	}
	return filepath.Join(cgroupRoot, clean), nil
}

func readScope(cgroupRoot, unit, path string) (ScopeMemory, error) {
	dir, err := scopeDir(cgroupRoot, unit, path)
	if err != nil {
		return ScopeMemory{}, err
	}
	m := ScopeMemory{Path: filepath.Clean("/" + path), StalledMicros: -1}
	for file, v := range map[string]*int64{"memory.current": &m.Current, "memory.high": &m.High, "memory.max": &m.Max} {
		if *v, err = readLimit(filepath.Join(dir, file)); err != nil {
			return ScopeMemory{}, err
		}
	}
	events, err := readCounts(filepath.Join(dir, "memory.events"))
	if err != nil {
		return ScopeMemory{}, err
	}
	m.HighEvents, m.OOMKills = events["high"], events["oom_kill"]
	if n, ok := readStalled(filepath.Join(dir, "memory.pressure")); ok {
		m.StalledMicros = n
	}
	return m, nil
}

// readLimit reads a cgroup file that holds one number of bytes or "max".
func readLimit(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return ParseLimit(b)
}

// ParseLimit parses a cgroup file that holds one number of bytes or "max",
// which is Unlimited.
func ParseLimit(b []byte) (int64, error) {
	s := strings.TrimSpace(string(b))
	if s == "max" {
		return Unlimited, nil
	}
	return strconv.ParseInt(s, 10, 64)
}

// readCounts reads a cgroup file of "name count" lines.
func readCounts(path string) (map[string]int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseCounts(b), nil
}

// ParseCounts parses a cgroup file of "name count" lines (memory.events);
// a line that is not one is skipped.
func ParseCounts(b []byte) map[string]int64 {
	out := map[string]int64{}
	s := bufio.NewScanner(strings.NewReader(string(b)))
	for s.Scan() {
		name, v, ok := strings.Cut(s.Text(), " ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			out[name] = n
		}
	}
	return out
}

// readStalled is the total of a pressure file's "some" line. ok is false
// without one: no such file, or pressure information switched off, which
// the kernel answers a read with an error.
func readStalled(path string) (n int64, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	return ParseStalled(b)
}

// ParseStalled is the total of a pressure file's "some" line, in
// microseconds. ok is false without one.
func ParseStalled(b []byte) (n int64, ok bool) {
	v, ok := someField(b, "total")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

// MemoryPressure is the "some avg10" of the pressure file at path
// (/proc/pressure/memory for the whole machine): the percentage of the last
// ten seconds in which at least one process waited for memory. ok is false
// without pressure information (no such file, or PSI switched off).
func MemoryPressure(path string) (avg10 float64, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, ok := someField(b, "avg10")
	if !ok {
		return 0, false
	}
	avg10, err = strconv.ParseFloat(v, 64)
	return avg10, err == nil
}

// someField is the value of name=… on a pressure file's "some" line.
func someField(b []byte, name string) (string, bool) {
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "some ") {
			continue
		}
		for _, f := range strings.Fields(line) {
			if v, found := strings.CutPrefix(f, name+"="); found {
				return v, true
			}
		}
	}
	return "", false
}

// cgroupOf is pid's cgroup below the cgroup2 mount, "" when it cannot be
// read or is the root.
func cgroupOf(root string, pid int) string {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if cg, ok := strings.CutPrefix(l, "0::"); ok && cg != "/" {
			return cg
		}
	}
	return ""
}
