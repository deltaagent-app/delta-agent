package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The names people use for a model. Everything an agent or a person names by
// hand is read here, against what the agents offer at that place and with the
// catalogue's families: there is no list of names beside those.
//
//	namedOptions   the models a name means, or an error with the names there are
//	exactModel     the one version it means now, for a card and the start on it
//	templateModel  the same for a template, which keeps a family as a family

// maxNamesTold bounds the possible names in a refusal.
const maxNamesTold = 12

// errModelName is a name for a model that means none that is offered, or
// several.
var errModelName = fmt.Errorf("%w", ErrInvalid)

// namedOptions are the options that name means: one version, however it is
// spelled, or else a family, of which it returns every version. suffix is a
// context suffix of Claude Code's ("[1m]") to keep. A name that fits models of
// several families, or none, is errModelName with the names that are possible.
func (s *choiceSnapshot) namedOptions(options []choiceOption, name string) (found []choiceOption, suffix string, family bool, err error) {
	base, rest, cut := strings.Cut(strings.ToLower(strings.TrimSpace(name)), "[")
	if cut {
		suffix = "[" + rest
	}
	among := options
	if provider, id, ok := strings.Cut(base, "/"); ok {
		base = id
		among = filterOptions(options, func(o choiceOption) bool { return providerOf(o.Model) == strings.TrimSpace(provider) })
	}
	catalog := s.Preferences.catalog
	key := modelcatalog.NameKey(base)
	read, claude := catalog.Read(strings.TrimSpace(base)), catalog.Read("claude-"+key)
	found = filterOptions(among, func(o choiceOption) bool {
		if key == "" {
			return false
		}
		return key == modelcatalog.NameKey(idWithoutProvider(o.Model)) || key == modelcatalog.NameKey(o.Label) ||
			o.Key != "" && (o.Key == read.ID || o.Key == claude.ID)
	})
	if len(found) == 0 {
		key := modelcatalog.FamilyKey(base)
		line := catalog.Read(key)
		found = filterOptions(among, func(o choiceOption) bool {
			return o.Line != "" && (o.Line == key || line.ID == "" && slices.Contains(line.Families, o.Line))
		})
		family = len(found) > 0
	}
	var kinds []string
	for _, o := range found {
		if k := nonEmpty(o.Line, o.Key); !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 1 {
		return found, suffix, family, nil
	}
	return nil, "", false, s.unclearModel(options, found, name, modelcatalog.FamilyKey(base))
}

// unclearModel refuses a name that means no one model or family, with those it
// comes close to: the ones that have all its words, else everything there is.
func (s *choiceSnapshot) unclearModel(options, fits []choiceOption, name, key string) error {
	name = truncate(strings.TrimSpace(name), 80)
	words := strings.Split(key, "-")
	if len(fits) == 0 && key != "" {
		fits = filterOptions(options, func(o choiceOption) bool {
			has := strings.Split(modelcatalog.NameKey(o.Label+" "+o.Model), "-")
			return !slices.ContainsFunc(words, func(w string) bool { return !slices.Contains(has, w) })
		})
	}
	if names := s.modelNames(fits, true); len(names) > 1 {
		return fmt.Errorf("%w: %q can mean several models here: %s. Name one of them", errModelName, name, toldNames(names))
	} else if len(names) == 1 {
		return fmt.Errorf("%w: no agent that can run here offers a model called %q. The closest is %s", errModelName, name, names[0])
	}
	names := s.modelNames(options, false)
	if len(names) == 0 {
		return fmt.Errorf("%w: no agent that can run here offers the model %q, or any other", errModelName, name)
	}
	return fmt.Errorf("%w: no agent that can run here offers a model called %q. Possible names: %s", errModelName, name, toldNames(names))
}

// modelNames are the names of options, each version once: those of a known
// family first, and without all only the newest of each family.
func (s *choiceSnapshot) modelNames(options []choiceOption, all bool) []string {
	var lined, other []string
	for _, o := range options {
		if !all && o.Line != "" && slices.ContainsFunc(options, func(x choiceOption) bool {
			return x.Line == o.Line && modelcatalog.Compare(x.Version, o.Version) > 0
		}) {
			continue
		}
		name := s.modelName(o)
		if slices.Contains(lined, name) || slices.Contains(other, name) {
			continue
		}
		if o.Line != "" {
			lined = append(lined, name)
		} else {
			other = append(other, name)
		}
	}
	return append(lined, other...)
}

// modelName is what a version is called: the catalogue's name, else the one
// its provider's list gives.
func (s *choiceSnapshot) modelName(o choiceOption) string {
	if label := s.Preferences.modelLabel(o.Key); label != o.Key {
		return label
	}
	return nonEmpty(o.Label, nonEmpty(o.Key, o.Model))
}

func toldNames(names []string) string {
	if more := len(names) - maxNamesTold; more > 0 {
		return strings.Join(names[:maxNamesTold], ", ") + fmt.Sprintf(" and %d more", more)
	}
	return strings.Join(names, ", ")
}

func idWithoutProvider(id string) string {
	return strings.TrimPrefix(id, providerOf(id)+"/")
}

// exactNamed is the version that the named model of the request means now: of
// a family the newest that is offered and that nothing blocks. The answer is a
// name that means that one version and nothing else. A used-up subscription or
// a spend limit is no reason against a model: that passes.
func (s *choiceSnapshot) exactNamed() (string, error) {
	options, err := s.onNamedPlan()
	if err != nil {
		return "", err
	}
	name := s.Request.Named.Model
	found, suffix, _, err := s.namedOptions(options, name)
	if err != nil {
		return "", err
	}
	for i := range found {
		found[i].Hold = nil
	}
	var out leftOut
	found = filterOptions(found, func(o choiceOption) bool { return s.mayRun(o, &out) })
	if len(found) == 0 {
		return "", s.nothingLeft(nil, out)
	}
	best := slices.MaxFunc(found, func(a, b choiceOption) int { return modelcatalog.Compare(a.Version, b.Version) })
	same := filterOptions(found, func(o choiceOption) bool { return o.Key == best.Key })
	if len(s.suited(same, func(string) (modelFit, bool) { return modelFit{}, true }, &out)) == 0 {
		return "", s.nothingLeft(nil, out) // the effort they named
	}
	if strings.Contains(name, "/") {
		return best.Model + suffix, nil // they named who offers it, too
	}
	label := s.modelName(best)
	if again, _, family, err := s.namedOptions(options, label); suffix == "" && err == nil && !family &&
		!slices.ContainsFunc(again, func(o choiceOption) bool { return o.Key != best.Key }) {
		return label, nil
	}
	return best.Key + suffix, nil
}

// onNamedPlan are the options on the subscription the person named, or all.
func (s *choiceSnapshot) onNamedPlan() ([]choiceOption, error) {
	plan := s.Request.Named.Subscription
	if plan == nil {
		return s.Options, nil
	}
	options := filterOptions(s.Options, func(o choiceOption) bool { return o.plan() == *plan })
	if len(options) == 0 {
		return nil, fmt.Errorf("%w: %s cannot run work here", ErrInvalid, s.Preferences.planLabel(*plan))
	}
	return options, nil
}

// exactModel is exactNamed for the task that in would create.
func (o *Orchestrator) exactModel(ctx context.Context, c Caller, in CreateTaskInput, req ChoiceRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	snap, err := o.choiceSnapshotOf(ctx, c, in, req)
	if err != nil {
		return "", err
	}
	return snap.exactNamed()
}

// templateModel is what a template of agent kind stores for a model that is
// named: an exact id, or for a family the choice of its newest version, which
// each task from the template settles when it starts. The name comes back as it
// is for an agent whose models cannot be listed.
func (o *Orchestrator) templateModel(ctx context.Context, c Caller, projectID, kind, name string) (string, error) {
	kind = strings.TrimSpace(kind)
	if strings.TrimSpace(name) == "" || !supportsModelSelection(kind) {
		return name, nil
	}
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	snap, err := o.choiceSnapshotOf(ctx, c, CreateTaskInput{ProjectID: projectID}, ChoiceRequest{})
	if err != nil {
		return "", err
	}
	options := filterOptions(snap.Options, func(o choiceOption) bool { return o.Kind == kind })
	if len(options) == 0 {
		return name, nil
	}
	found, suffix, family, err := snap.namedOptions(options, name)
	if err != nil {
		return "", err
	}
	if kind != transcript.AgentClaude {
		suffix = ""
	}
	stored := func(o choiceOption) string {
		if family && suffix == "" && o.Family != "" {
			return modelcatalog.Choice{Provider: providerOf(o.Model), Family: o.Family}.String()
		}
		return o.Model + suffix
	}
	slices.SortStableFunc(found, func(a, b choiceOption) int { return modelcatalog.Compare(b.Version, a.Version) })
	// The agent's own models go before those of a provider it also runs.
	for _, o := range found {
		if providerOf(o.Model) == "" {
			return stored(o), nil
		}
	}
	for _, o := range found {
		if providerOf(o.Model) != providerOf(found[0].Model) {
			return "", fmt.Errorf("%w: several providers offer %q: name one of %s, %s", ErrInvalid, truncate(name, 80), stored(found[0]), stored(o))
		}
	}
	return stored(found[0]), nil
}
