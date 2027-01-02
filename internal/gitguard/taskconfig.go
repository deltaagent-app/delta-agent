package gitguard

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

// repositoryConfig reads the repository's own configuration, without the
// operator's.
func repositoryConfig(ctx context.Context, dir string) ([]setting, error) {
	out, err := hostGit(ctx, dir, nil, "config", "--list", "--show-scope", "--includes", "-z")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(out, "\x00")
	var all []setting
	for i := 0; i+1 < len(parts); i += 2 {
		if scope := strings.TrimSpace(parts[i]); scope != "local" && scope != "worktree" {
			continue
		}
		key, value, ok := strings.Cut(parts[i+1], "\n")
		if !ok {
			value = "true" // a key without a value
		}
		all = append(all, setting{key: key, value: value})
	}
	return all, nil
}

// notForTask are the sections and keys a task's config goes without: they
// hold credentials, say where the repository's own files are, or are set by
// taskConfig. A name with a dot at its end is a whole section.
var notForTask = []string{
	"credential.", "http.", "include.", "includeif.", "extensions.", "gc.", "maintenance.",
	"core.repositoryformatversion", "core.bare", "core.worktree", "core.fsmonitor", "core.splitindex",
	"core.logallrefupdates", "lfs.storage",
}

// taskConfig is the config file of a task's Git folder: the repository's
// settings, without credentials and without the branches it does not show.
// It is the agent's from then on; the host never reads it back.
func taskConfig(settings []setting, st *taskState) []byte {
	var b strings.Builder
	version, format := "0", ""
	for _, s := range settings {
		if s.key == "extensions.objectformat" && s.value != "sha1" {
			version, format = "1", s.value
		}
	}
	fmt.Fprintf(&b, "[core]\n\trepositoryformatversion = %s\n\tbare = false\n\tlogallrefupdates = true\n", version)
	if format != "" {
		fmt.Fprintf(&b, "[extensions]\n\tobjectformat = %s\n", configValue(format))
	}
	b.WriteString("[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n")
	for _, s := range settings {
		section, rest, ok := strings.Cut(s.key, ".")
		if !ok || leftOut(s.key) {
			continue
		}
		sub, name := "", rest
		if i := strings.LastIndexByte(rest, '.'); i >= 0 {
			sub, name = rest[:i], rest[i+1:]
		}
		if section == "branch" && sub != "" && "refs/heads/"+sub != st.Branch && "refs/heads/"+sub != st.Target {
			continue
		}
		if sub != "" {
			sub = withoutPassword(sub)
			fmt.Fprintf(&b, "[%s \"%s\"]\n", section, strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(sub))
		} else {
			fmt.Fprintf(&b, "[%s]\n", section)
		}
		fmt.Fprintf(&b, "\t%s = %s\n", name, configValue(withoutPassword(s.value)))
	}
	return []byte(b.String())
}

func leftOut(key string) bool {
	for _, k := range notForTask {
		if key == k || strings.HasSuffix(k, ".") && strings.HasPrefix(key, k) {
			return true
		}
	}
	return false
}

func configValue(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(v) + `"`
}

// withoutPassword is v without the sign-in an address can hold.
func withoutPassword(v string) string {
	scheme, rest, ok := strings.Cut(v, "://")
	if !ok || !strings.Contains(rest, "@") {
		return v
	}
	u, err := url.Parse(v)
	if err != nil {
		// Not an address Go reads: drop all up to the last @ of the host.
		host, path, _ := strings.Cut(rest, "/")
		return scheme + "://" + host[strings.LastIndexByte(host, '@')+1:] + "/" + path
	}
	if scheme == "ssh" || strings.HasSuffix(scheme, "+ssh") {
		if u.User != nil {
			u.User = url.User(u.User.Username())
		}
		return u.String()
	}
	u.User = nil
	return u.String()
}

// lfsObjects is where the repository keeps its Git LFS files.
func lfsObjects(common string, settings []setting) string {
	storage := "lfs"
	for _, s := range settings {
		if s.key == "lfs.storage" && s.value != "" {
			storage = s.value
		}
	}
	if !filepath.IsAbs(storage) {
		storage = filepath.Join(common, storage)
	}
	return filepath.Join(storage, "objects")
}
