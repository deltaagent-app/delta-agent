package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
)

// ParseTaskScopeUnit reads the task and run ids taskScopeUnit named unit
// after. ok is false for any other unit name or one without both ids.
func ParseTaskScopeUnit(unit string) (taskID, runID string, ok bool) {
	return parseTaskScopeUnit(unit)
}

// OwnsTaskScope reports whether the transient scope unit of task taskID was
// started from this data directory. It checks the scope's mark file first and
// falls back to the run wrapper scripts for a run started by a build without
// marks. Unsafe unit names and an absent data directory own nothing.
func OwnsTaskScope(dataDir, taskID, unit string) bool {
	dataDir = strings.TrimSpace(dataDir)
	taskID = strings.TrimSpace(taskID)
	if dataDir == "" || taskID == "" || unsafeScopeUnit(unit) {
		return false
	}
	mark := filepath.Join(dataDir, taskScopeRootName, fsSafe(taskID), unit)
	if b, err := readBoundedRegular(mark, maxScopeMark); err == nil {
		if strings.TrimSpace(string(b)) == mark {
			return true
		}
	}
	bin := filepath.Join(filepath.Dir(mark), "bin")
	entries, err := os.ReadDir(bin)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(bin, e.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		b, err := readBoundedRegular(path, maxScopeMark)
		if err == nil && strings.Contains(string(b), shellQuote(unit)) &&
			strings.Contains(string(b), shellQuote(filepath.Join(bin, taskScopeKeeperName))) {
			return true
		}
	}
	return false
}

func unsafeScopeUnit(unit string) bool {
	if unit == "" || unit == "." || unit == ".." {
		return true
	}
	return strings.ContainsAny(unit, "/\\\x00")
}

func readBoundedRegular(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// StripAgentAccess removes the ACL grants the agent user was given under
// paths and on their ancestor directories, on this machine. It is a no-op
// when [agent_user] is not configured. Missing paths are skipped; failures
// are returned so the caller can stop before deleting anything else.
func StripAgentAccess(ctx context.Context, cfg config.Config, paths []string) error {
	if !cfg.AgentUser.Enabled() {
		return nil
	}
	agent := cfg.AgentUser.Name
	op := fmt.Sprintf("u:%s,d:u:%s,d:u:%d", agent, agent, os.Getuid())
	var errs []error
	seenTree := make(map[string]bool)
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		path = filepath.Clean(path)
		if seenTree[path] {
			continue
		}
		seenTree[path] = true
		st, err := thisMachine.stat(ctx, path)
		if err != nil {
			errs = append(errs, fmt.Errorf("strip agent access from %s: %w", path, err))
			continue
		}
		if !st.exists {
			continue
		}
		if err := setfaclOn(ctx, thisMachine, "-R", "-x", op, path); err != nil {
			errs = append(errs, err)
		}
		// Removing the entries can leave an ACL mask behind; clear it when
		// setfacl can, but the grants are already gone if this fails.
		_ = setfaclOn(ctx, thisMachine, "-R", "-x", "m::,d:m::", path)
	}

	seenAncestor := make(map[string]bool)
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		for d := filepath.Dir(filepath.Clean(path)); ; d = filepath.Dir(d) {
			if !seenAncestor[d] {
				seenAncestor[d] = true
				st, err := thisMachine.stat(ctx, d)
				if err != nil {
					errs = append(errs, fmt.Errorf("strip agent access from %s: %w", d, err))
				} else if st.exists && st.uid == os.Getuid() {
					acl, err := readACLOn(ctx, thisMachine, d)
					if err != nil {
						errs = append(errs, err)
					} else if _, ok := acl["user:"+agent]; ok {
						if err := setfaclOn(ctx, thisMachine, "-x", "u:"+agent, d); err != nil {
							errs = append(errs, err)
						}
					}
				}
			}
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	return errors.Join(errs...)
}
