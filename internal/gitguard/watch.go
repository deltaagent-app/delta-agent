package gitguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Nothing in this package protects the Git that a person runs in a terminal:
// it reads the repository as the agent left it. Look says when that Git would
// meet something an agent can have put there, so that the person can be told.

// mounted is the record of the files and folders that the container of a run
// has mounted read-only. It is on disk only, for the next process.
type mounted struct {
	Run string `json:"run"`
	// Files are their identities (identity) when the container started.
	Files map[string]string `json:"files"`
	At    time.Time         `json:"at"`
}

// mountedFor is how long the record of a run is kept that nobody ended.
const mountedFor = 90 * 24 * time.Hour

// Look is what the Git a person runs themselves meets in the repository of a
// folder that an isolated agent works in.
type Look struct {
	// Replaced are files that the run's container had mounted read-only and
	// that were replaced since: the container can write them.
	Replaced []string
	// Programs are the settings that can run a program and were not there
	// before the repository's first isolated agent.
	Programs []string
	// Moved says that the folder no longer leads to its own repository.
	Moved bool
}

// Started records what the container of run, which is about to start in dir,
// has mounted read-only. Isolate was called for dir before.
func (s *Store) Started(ctx context.Context, run, dir string) error {
	if s == nil {
		return nil
	}
	ws := registry.workspaceAt(realPath(dir))
	if ws == nil || !ws.Isolated {
		return nil
	}
	repo, err := ws.repo(ctx, dir)
	if err != nil {
		return err
	}
	m := &mounted{Run: run, Files: map[string]string{}, At: time.Now().UTC()}
	for _, mount := range repo.Mounts {
		if id := identity(mount.Source); mount.ReadOnly && id != "" {
			m.Files[mount.Source] = id
		}
	}
	if len(m.Files) == 0 {
		return nil
	}
	return writeRecord(s.mountedFile(run), record{Mounted: m})
}

// Ended drops the record of run.
func (s *Store) Ended(run string) {
	if s != nil {
		_ = os.Remove(s.mountedFile(run))
	}
}

func (s *Store) mountedFile(run string) string { return recordFile(s.dir, "mounted", run) }

// Look looks at the repository of dir, where run's isolated agent works. It
// finds nothing where no isolated agent is recorded.
func (s *Store) Look(ctx context.Context, run, dir string) (Look, error) {
	if s == nil {
		return Look{}, nil
	}
	replaced, err := s.replaced(run)
	l := Look{Replaced: replaced}
	if err != nil {
		return l, err
	}
	ws := registry.workspaceAt(realPath(dir))
	if ws == nil || !ws.Isolated || ws.Common == "" {
		return l, nil
	}
	if ws.verify() != nil {
		if ws = ws.accepted(); ws == nil {
			l.Moved = true
			return l, nil
		}
	}
	r := ws.repository()
	// This also takes the configuration as it is when the person deleted the
	// record.
	if _, err := audit(ctx, r); !errors.Is(err, ErrChanged) {
		return l, err
	}
	c, err := registry.sharedNow(r.common)
	if err != nil {
		l.Moved = true
		return l, nil
	}
	settings, err := listConfig(ctx, r)
	if err != nil {
		return l, err
	}
	for _, s := range settings {
		if s.mayRun(r, settings) && (c == nil || !slices.Contains(c.Accepted, s.digest())) {
			l.Programs = append(l.Programs, shownKey(s.key))
		}
	}
	slices.Sort(l.Programs)
	l.Programs = slices.Compact(l.Programs)
	return l, nil
}

// replaced are the files of run's record that are not there as they were.
func (s *Store) replaced(run string) ([]string, error) {
	path := s.mountedFile(run)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var rec record
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil {
		return nil, fmt.Errorf("git guard: read %s: %w", path, err)
	}
	if rec.Mounted == nil {
		return nil, nil
	}
	var out []string
	for file, id := range rec.Mounted.Files {
		if identity(file) != id {
			out = append(out, file)
		}
	}
	slices.Sort(out)
	return out, nil
}

// identity tells the file at path from any other that takes its place, ""
// when that is not known. The inode alone does not: ext4 gives the number of a
// replaced file to the next one, and git push -u replaces config twice. Where
// the filesystem keeps no time of birth the inode has to do.
func identity(path string) string {
	ino := inode(path)
	if ino == 0 {
		return ""
	}
	id := strconv.FormatUint(ino, 10)
	if born := birth(path); born != 0 {
		id += "-" + strconv.FormatInt(born, 10)
	}
	return id
}

// shownKeyLimit bounds a key that is shown: its middle part is free text, which
// the agent may have written.
const shownKeyLimit = 80

// shownKey is a setting's key on one line.
func shownKey(key string) string {
	key = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, key)
	if r := []rune(key); len(r) > shownKeyLimit {
		key = string(r[:shownKeyLimit]) + "…"
	}
	return key
}
