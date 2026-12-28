package runner

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// What a runner tells the server for pools and runner-only projects:
// the plan usage of the agents signed in on this machine, so the
// server's queue holds this runner's tasks when its account is at its
// limit, and the folders here, for the project folder picker.

// usageState is the runner's plan-usage collector and what the server last
// asked it to report. The collector caches each provider itself (Claude at
// most every five minutes), so the server can ask as often as its queue
// needs.
type usageState struct {
	once      sync.Once
	collector *limits.Collector

	mu    sync.Mutex
	kinds []string
	held  map[string]limits.HeldLogin
}

// usageCollector returns the runner's collector, made on first use: the
// runner's own home, its default Claude account only, plus any held sign-in
// the server passes for a Claude account (authoritative for plan usage).
func (r *Runner) usageCollector() *limits.Collector {
	r.usage.once.Do(func() {
		r.usage.collector = limits.New(limits.Options{
			Home:    r.home,
			Version: r.opts.Version,
			Kinds: func() []string {
				r.usage.mu.Lock()
				defer r.usage.mu.Unlock()
				return slices.Clone(r.usage.kinds)
			},
			HeldLogins: func() map[string]limits.HeldLogin {
				r.usage.mu.Lock()
				defer r.usage.mu.Unlock()
				return maps.Clone(r.usage.held)
			},
		})
	})
	return r.usage.collector
}

// limitKinds are the kinds the server asked for that this runner has.
func (r *Runner) limitKinds(asked []string) []string {
	out := make([]string, 0, len(asked))
	for _, kind := range asked {
		if slices.Contains(r.hello.Agents, kind) && !slices.Contains(out, kind) {
			out = append(out, kind)
		}
	}
	return out
}

func (r *Runner) limitsRead(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.LimitsRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	kinds := r.limitKinds(in.Kinds)
	held := make(map[string]limits.HeldLogin, len(in.HeldLogins)+len(in.HeldCredentials))
	for account, method := range in.HeldLogins {
		held[account] = limits.HeldLogin{Method: method}
	}
	for account, login := range in.HeldCredentials {
		held[account] = login
	}
	r.usage.mu.Lock()
	r.usage.kinds = kinds
	r.usage.held = held
	r.usage.mu.Unlock()
	c := r.usageCollector()
	var snap limits.Snapshot
	if in.Refresh {
		snap = c.Refresh(req.Context())
	} else {
		snap = c.Snapshot(req.Context())
	}
	if snap.Providers == nil {
		snap.Providers = []limits.Provider{}
	}
	runnerapi.WriteJSON(w, http.StatusOK, snap)
}

// folders lists the directories in one folder of this machine, the way the
// server's GET /api/fs does on its own: directories only (links followed),
// visible ones first, by name.
func (r *Runner) folders(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.FoldersRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	path := strings.TrimSpace(in.Path)
	switch {
	case path == "" || path == "~":
		path = r.home
	case strings.HasPrefix(path, "~/"):
		path = filepath.Join(r.home, strings.TrimPrefix(path, "~/"))
	}
	if !absolute(w, "path", path) {
		return
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		code := ""
		if os.IsNotExist(err) {
			code = runnerapi.CodeNotFound
		}
		runnerapi.WriteError(w, http.StatusBadRequest, code, "cannot open "+path+": "+err.Error())
		return
	}
	if !info.IsDir() {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, path+" is not a directory")
		return
	}
	dir, err := os.Open(path)
	if err != nil {
		runnerapi.WriteError(w, http.StatusBadRequest, "", "cannot open "+path+": "+err.Error())
		return
	}
	dirents, err := dir.ReadDir(runnerapi.MaxFolders + 1)
	_ = dir.Close()
	if err != nil && len(dirents) == 0 {
		runnerapi.WriteError(w, http.StatusBadRequest, "", "cannot read "+path+": "+err.Error())
		return
	}
	out := runnerapi.FoldersResponse{Path: path, Home: r.home, Entries: make([]runnerapi.Folder, 0, len(dirents))}
	if parent := filepath.Dir(path); parent != path {
		out.Parent = parent
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		out.Git = true
	}
	for _, entry := range dirents {
		if len(out.Entries) >= runnerapi.MaxFolders {
			out.Truncated = true
			break
		}
		full := filepath.Join(path, entry.Name())
		st, err := os.Stat(full) // follows links, so linked checkouts show
		if err != nil || !st.IsDir() {
			continue
		}
		out.Entries = append(out.Entries, runnerapi.Folder{
			Name: entry.Name(), Path: full, Hidden: strings.HasPrefix(entry.Name(), "."),
		})
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if a.Hidden != b.Hidden {
			return !a.Hidden
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	runnerapi.WriteJSON(w, http.StatusOK, out)
}
