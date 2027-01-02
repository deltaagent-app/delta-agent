package gitguard

import (
	"regexp"
	"slices"
	"strings"
)

// shellWord is a config key or a remote's name that a shell takes as it is.
// Who writes the repository's config could otherwise put a command in the one
// that refusePartial shows to a person.
var shellWord = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*$`)

// refusePartial refuses a partial clone, whose Git downloads what is missing
// while it works: that takes the network and the sign-in the agent does not
// have. The host does not download it before the start either. Git knows no
// limit on the size of a fetch, it would have to happen again whenever the
// target branch moves, and it fills up a clone that a person kept small.
func refusePartial(path string, settings []setting) error {
	var keys, remotes []string
	add := func(list *[]string, s string) {
		if !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	for _, s := range settings {
		if s.key == "extensions.partialclone" {
			add(&keys, s.key)
			add(&remotes, s.value)
			continue
		}
		rest, ok := strings.CutPrefix(s.key, "remote.")
		if !ok {
			continue
		}
		name, promisor := strings.CutSuffix(rest, ".promisor")
		if promisor && s.value == "false" {
			continue
		}
		if !promisor {
			// A filter alone makes Git take the remote for one that has the rest.
			if name, ok = strings.CutSuffix(rest, ".partialclonefilter"); !ok {
				continue
			}
		}
		add(&keys, s.key)
		add(&remotes, name)
	}
	if len(keys) == 0 {
		return nil
	}
	const why = "%s is a partial clone, which downloads missing files while Git works, and the sandbox has no sign-in for that. Use a full clone, "
	if slices.ContainsFunc(append(slices.Clone(keys), remotes...), func(s string) bool { return !shellWord.MatchString(s) }) {
		return unsupported(why+"or fetch everything with git fetch --refetch --no-filter and then remove these settings: %q", path, keys)
	}
	var steps []string
	for _, r := range remotes {
		steps = append(steps, "git fetch --refetch --no-filter "+r)
	}
	for _, k := range keys {
		steps = append(steps, "git config --unset-all "+k)
	}
	return unsupported(why+"or make this one full, which downloads its whole history. In the project's folder, run: %s", path, strings.Join(steps, " && "))
}
