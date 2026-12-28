package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Connections and shared secrets are defined once, in the global settings,
// and shared with projects: every project (the default) or only the ones
// listed. A connection a project is shared with can still be switched off by
// that project; a shared secret can be overridden there by a project secret
// of the same name.

// maxShareProjects bounds a scope of projects.
const maxShareProjects = 500

// applyShare merges a scope and projects input onto the current values and
// checks the result. A scope of projects needs at least one known project
// when the input touches either field; an edit that does not keeps the stored
// list, even one that lost its last project to a deletion.
func (o *Orchestrator) applyShare(ctx context.Context, scope model.ShareScope, projects []string, inScope *string, inProjects *[]string) (model.ShareScope, []string, error) {
	if inScope != nil {
		switch s := model.ShareScope(strings.ToLower(strings.TrimSpace(*inScope))); s {
		case model.ShareAll, model.ShareProjects:
			scope = s
		default:
			return "", nil, fmt.Errorf("%w: scope must be all or projects", ErrInvalid)
		}
	}
	if scope != model.ShareProjects {
		scope = model.ShareAll
	}
	if inProjects != nil {
		if scope == model.ShareAll && len(*inProjects) > 0 {
			return "", nil, fmt.Errorf("%w: projects apply to a scope of projects; set scope to projects, or leave projects out to share with every project", ErrInvalid)
		}
		projects = dedupeProjects(*inProjects)
	}
	if scope == model.ShareAll {
		return scope, []string{}, nil
	}
	if inScope == nil && inProjects == nil {
		return scope, append([]string{}, projects...), nil
	}
	if len(projects) == 0 {
		return "", nil, fmt.Errorf("%w: choose at least one project, or share with every project", ErrInvalid)
	}
	if len(projects) > maxShareProjects {
		return "", nil, fmt.Errorf("%w: at most %d projects", ErrInvalid, maxShareProjects)
	}
	for _, id := range projects {
		if _, err := o.st.GetProject(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", nil, fmt.Errorf("%w: unknown project %s", ErrInvalid, id)
			}
			return "", nil, err
		}
	}
	return scope, projects, nil
}

// dedupeProjects trims project ids and drops empty and repeated ones,
// keeping their order.
func dedupeProjects(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, id := range in {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// sameProjects reports whether two allow-lists hold the same projects.
func sameProjects(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, id := range a {
		set[id] = true
	}
	for _, id := range b {
		if !set[id] {
			return false
		}
	}
	return true
}

// shareAudit is the timeline's account of a scope: the scope and, for a
// scope of projects, their ids.
func shareAudit(extra map[string]any, scope model.ShareScope, projects []string) {
	extra["scope"] = string(scope)
	if scope == model.ShareProjects {
		extra["projects"] = append([]string{}, projects...)
	}
}
