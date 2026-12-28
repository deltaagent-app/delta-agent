//go:build linux

package termhost

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// processesInGroup lists the processes whose process group is pgrp, read
// from /proc. Processes that exit while they are being read are skipped.
func processesInGroup(pgrp int) ([]processEntry, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []processEntry
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		name, group, ok := readStat(pid)
		if !ok || group != pgrp {
			continue
		}
		p := processEntry{PID: pid, Name: name}
		if raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")); err == nil {
			raw = bytes.TrimRight(raw, "\x00")
			if len(raw) > 0 {
				p.Argv = strings.Split(string(raw), "\x00")
			}
		}
		if cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd")); err == nil {
			p.Cwd = cwd
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

// readStat returns a process's command name and process group from
// /proc/<pid>/stat. The name is in parentheses and may itself contain spaces
// or parentheses, so the fields after it are found from the last ')'.
func readStat(pid int) (name string, pgrp int, ok bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, false
	}
	open := bytes.IndexByte(raw, '(')
	end := bytes.LastIndexByte(raw, ')')
	if open < 0 || end < open {
		return "", 0, false
	}
	name = string(raw[open+1 : end])
	// After ")": state ppid pgrp ...
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 3 {
		return "", 0, false
	}
	pgrp, err = strconv.Atoi(fields[2])
	if err != nil {
		return "", 0, false
	}
	return name, pgrp, true
}
