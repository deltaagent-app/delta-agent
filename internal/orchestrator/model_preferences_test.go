package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// everyProject reaches every project, as the operator does.
var everyProject = SourceReader{Reaches: func(string) bool { return true }}

var (
	planClaude   = model.UsagePlan{Kind: "claude", Account: DefaultClaudeAccountID}
	planCodex    = model.UsagePlan{Kind: "codex"}
	planOpenCode = model.UsagePlan{Kind: "opencode"}
)

// setPreferences saves what owner sets in one scope, whatever was there.
func setPreferences(t *testing.T, o *Orchestrator, owner, scope, id string, p model.ModelPreferences) {
	t.Helper()
	p.PreferenceScope = model.PreferenceScope{Scope: scope, ID: id}
	stored, err := o.st.ListModelPreferences(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stored {
		if s.PreferenceScope == p.PreferenceScope {
			p.Revision = s.Revision
		}
	}
	if _, err := o.SetModelPreferences(t.Context(), owner, p, everyProject); err != nil {
		t.Fatalf("SetModelPreferences %s %s: %v", scope, id, err)
	}
}

func effective(t *testing.T, o *Orchestrator, owner, project, agent string) *EffectivePreferences {
	t.Helper()
	e, err := o.EffectivePreferences(t.Context(), owner, project, agent)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func preferenceTest(t *testing.T) (*Orchestrator, *model.Project, *model.ThreadAgent) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	noManagedSettings(t, o)
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "codex", "opencode", "agy"} })
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5", "sonnet 5.6", "haiku 5.5")
	project := createTestProject(t, o, "Atlas", t.TempDir())
	agent, err := o.CreateThreadAgent(t.Context(), chatOwner, ThreadAgentInput{Name: "Lead"}, everyProject)
	if err != nil {
		t.Fatal(err)
	}
	return o, project, agent
}

// The narrowest scope that sets an order wins, apart for subscriptions and
// families; blocks add up, win over an order, and are never lifted.
func TestEffectivePreferencesPrecedence(t *testing.T) {
	type settings = model.ModelPreferences
	plans := func(p ...model.UsagePlan) []model.UsagePlan { return append([]model.UsagePlan{}, p...) }
	fams := func(f ...string) []string { return append([]string{}, f...) }
	for _, tc := range []struct {
		name                      string
		everywhere, project, lead *settings
		plans                     []model.UsagePlan
		plansFrom                 string
		families                  []string
		familiesFrom              string
		blocks                    []string
	}{
		{name: "nothing set"},
		{
			name:       "the widest applies when nothing narrower is set",
			everywhere: &settings{Plans: plans(planCodex, planClaude), Families: fams("claude-opus", "gpt-sol")},
			project:    &settings{}, lead: &settings{},
			plans: plans(planCodex, planClaude), plansFrom: "everywhere",
			families: fams("claude-opus", "gpt-sol"), familiesFrom: "everywhere",
		},
		{
			name:       "the project before all work",
			everywhere: &settings{Plans: plans(planCodex), Families: fams("gpt-sol")},
			project:    &settings{Plans: plans(planClaude)},
			plans:      plans(planClaude), plansFrom: "project",
			families: fams("gpt-sol"), familiesFrom: "everywhere",
		},
		{
			name:       "the agent before the project, each order apart",
			everywhere: &settings{Plans: plans(planCodex), Families: fams("gpt-sol")},
			project:    &settings{Plans: plans(planClaude), Families: fams("claude-haiku")},
			lead:       &settings{Families: fams("claude-sonnet")},
			plans:      plans(planClaude), plansFrom: "project",
			families: fams("claude-sonnet"), familiesFrom: "agent",
		},
		{
			name:       "an empty order is an order",
			everywhere: &settings{Plans: plans(planCodex)}, lead: &settings{Plans: plans()},
			plansFrom: "agent",
		},
		{
			name:       "a block wins over an order, also a narrower one",
			everywhere: &settings{BlockedPlans: plans(planCodex), BlockedFamilies: fams("claude-opus")},
			project:    &settings{Plans: plans(planCodex, planClaude)},
			lead:       &settings{Families: fams("claude-opus", "claude-sonnet")},
			plans:      plans(planClaude), plansFrom: "project",
			families: fams("claude-sonnet"), familiesFrom: "agent",
			blocks: fams("everywhere subscription codex", "everywhere family claude-opus"),
		},
		{
			name:       "blocks add up and an empty narrower list lifts none",
			everywhere: &settings{BlockedPlans: plans(planCodex)},
			project:    &settings{BlockedPlans: plans(), BlockedModels: fams("claude-opus-5-5[1m]")},
			lead:       &settings{BlockedPlans: plans(planCodex, planOpenCode), BlockedFamilies: fams("gpt-sol")},
			blocks: fams("everywhere subscription codex", "project model claude-opus-5-5",
				"agent subscription codex", "agent subscription opencode", "agent family gpt-sol"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, project, lead := preferenceTest(t)
			for _, s := range []struct {
				scope, id string
				p         *settings
			}{
				{model.PreferenceAgent, lead.ID, tc.lead},
				{model.PreferenceProject, project.ID, tc.project},
				{model.PreferenceEverywhere, "", tc.everywhere},
			} {
				if s.p != nil {
					setPreferences(t, o, chatOwner, s.scope, s.id, *s.p)
				}
			}
			got := effective(t, o, chatOwner, project.ID, lead.ID)
			from := func(s *model.PreferenceScope) string {
				if s == nil {
					return ""
				}
				return s.Scope
			}
			if !slices.Equal(got.Plans, tc.plans) || from(got.PlansScope) != tc.plansFrom {
				t.Errorf("subscriptions %v from %q, want %v from %q", got.Plans, from(got.PlansScope), tc.plans, tc.plansFrom)
			}
			if !slices.Equal(got.Families, tc.families) || from(got.FamiliesScope) != tc.familiesFrom {
				t.Errorf("families %v from %q, want %v from %q", got.Families, from(got.FamiliesScope), tc.families, tc.familiesFrom)
			}
			var blocks []string
			for _, b := range got.Blocks {
				what := b.Family + b.Model
				if b.Plan != nil {
					what = b.Plan.Kind
				}
				blocks = append(blocks, b.Scope+" "+b.Kind+" "+what)
			}
			if !slices.Equal(blocks, tc.blocks) {
				t.Errorf("blocks %q, want %q", blocks, tc.blocks)
			}
		})
	}
}

// What a block covers, over every platform, provider prefix and alias, and
// what the limits of the server and the project add.
func TestPreferenceCheck(t *testing.T) {
	o, project, _ := preferenceTest(t)
	work := addTestClaudeAccount(t, o, "Work")
	type settings = model.ModelPreferences
	opus := settings{BlockedFamilies: []string{"claude-opus"}}
	opus55 := settings{BlockedModels: []string{"claude-opus-5-5"}}
	for i, tc := range []struct {
		name                 string
		set                  settings
		policy               model.ProjectCostPolicy
		allowed              []string
		kind, account, model string
		want                 string
		block                bool
	}{
		{name: "nothing set", kind: "claude", want: ""},
		{name: "family by id", set: opus, kind: "claude", model: "claude-opus-5-6", want: RefusedFamily, block: true},
		{name: "family with a context suffix", set: opus, kind: "claude", model: "claude-opus-5-6[1m]", want: RefusedFamily, block: true},
		{name: "family by alias", set: opus, kind: "claude", model: "opus", want: RefusedFamily, block: true},
		{name: "family by a mixed alias", set: opus, kind: "claude", model: "opusplan", want: RefusedFamily, block: true},
		{name: "family as a family", set: opus, kind: "claude", model: "claude-opus,newest", want: RefusedFamily, block: true},
		{name: "family on Claude Agent", set: opus, kind: "opencode", model: "claude-agent/opus", want: RefusedFamily, block: true},
		{name: "family on Antigravity", set: opus, kind: "agy", model: "claude-opus-4-6-thinking", want: RefusedFamily, block: true},
		{name: "another family", set: opus, kind: "claude", model: "claude-sonnet-5-6"},
		{name: "family of a provider", set: settings{BlockedFamilies: []string{"glm"}}, kind: "claude", model: "opencode-go/glm-5.4", want: RefusedFamily, block: true},
		{name: "a sibling of a blocked family", set: settings{BlockedFamilies: []string{"glm"}}, kind: "claude", model: "opencode-go/glm-5.4-flash"},
		{name: "the CLI's default may be of it", set: opus, kind: "claude", want: RefusedUnknownModel, block: true},
		{name: "Codex never defaults to it", set: opus, kind: "codex"},
		{name: "OpenCode may", set: opus, kind: "opencode", want: RefusedUnknownModel, block: true},

		{name: "version", set: opus55, kind: "claude", model: "claude-opus-5-5[1m]", want: RefusedModel, block: true},
		{name: "version on another platform", set: opus55, kind: "opencode", model: "claude-agent/claude-opus-5-5", want: RefusedModel, block: true},
		{name: "another version", set: opus55, kind: "claude", model: "claude-opus-5-6"},
		{name: "an alias may be the version", set: opus55, kind: "claude", model: "opus", want: RefusedUnknownModel, block: true},
		{name: "an alias of another family", set: opus55, kind: "claude", model: "sonnet"},
		{name: "unknown model by id", set: settings{BlockedModels: []string{"something-new"}}, kind: "opencode", model: "mistral/something-new", want: RefusedModel, block: true},

		{name: "subscription", set: settings{BlockedPlans: []model.UsagePlan{planClaude}}, kind: "claude", model: "claude-opus-5-6", want: RefusedSubscription, block: true},
		{name: "subscription through OpenCode", set: settings{BlockedPlans: []model.UsagePlan{planClaude}}, kind: "opencode", model: "claude-agent/opus", want: RefusedSubscription, block: true},
		{name: "another account", set: settings{BlockedPlans: []model.UsagePlan{planClaude}}, kind: "claude", account: work.ID, model: "opus"},
		{name: "a provider's plan", set: settings{BlockedPlans: []model.UsagePlan{planOpenCode}}, kind: "claude", model: "opencode-go/glm-5.4", want: RefusedSubscription, block: true},
		{name: "OpenCode's default may spend it", set: settings{BlockedPlans: []model.UsagePlan{planCodex}}, kind: "opencode", want: RefusedUnknownModel, block: true},

		{name: "agent off", allowed: []string{"claude"}, kind: "codex", want: RefusedAgentOff},
		{name: "policy without the agent", policy: model.ProjectCostPolicy{AllowedAgentKinds: []string{"claude"}}, kind: "codex", want: RefusedProjectPolicy},
		{name: "policy without the account", policy: model.ProjectCostPolicy{AllowedClaudeAccounts: []string{work.ID}}, kind: "claude", model: "opus", want: RefusedProjectPolicy},
		{name: "policy with the account", policy: model.ProjectCostPolicy{AllowedClaudeAccounts: []string{work.ID}}, kind: "claude", account: work.ID, model: "opus"},
		{name: "a preference lifts no policy", set: settings{Plans: []model.UsagePlan{planCodex}},
			policy: model.ProjectCostPolicy{AllowedAgentKinds: []string{"claude"}}, kind: "codex", want: RefusedProjectPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", tc.set)
			allowed := tc.allowed
			if allowed == nil {
				allowed = []string{"claude", "codex", "opencode", "agy"}
			}
			setConfig(o, func(c *config.Config) { c.Agents.Allowed = allowed })
			if err := o.SetProjectCostPolicy(t.Context(), project.ID, int64(i+1), tc.policy); err != nil {
				t.Fatal(err)
			}
			e := effective(t, o, chatOwner, project.ID, "")
			c := AgentCandidate{Kind: tc.kind, Account: tc.account, Model: tc.model}
			r := e.Check(c)
			switch {
			case tc.want == "":
				if r != nil {
					t.Fatalf("refused: %+v", r)
				}
			case r == nil || r.Reason != tc.want || r.Message == "" || (r.Block != nil) != tc.block:
				t.Fatalf("got %+v, want %s", r, tc.want)
			}
			// A picker marks only what surely is blocked.
			marked := e.Blocked(c) != nil
			if want := tc.block && tc.want != RefusedUnknownModel; marked != want {
				t.Errorf("marked %v, want %v", marked, want)
			}
			if len(tc.set.Plans) > 0 && len(e.Plans) != 0 {
				t.Errorf("the order holds what the policy leaves out: %v", e.Plans)
			}
		})
	}
}

// A family means its newest version that is not blocked.
func TestResolveModelPassesOverBlockedVersions(t *testing.T) {
	o, _, _ := preferenceTest(t)
	resolve := func(mdl string) (ResolvedModel, error) {
		return o.ResolveModel(t.Context(), ModelRequest{Kind: "claude", Model: mdl, Preferences: effective(t, o, chatOwner, "", "")})
	}
	const family = "claude-opus,newest"
	if got, err := resolve(family); err != nil || got.ID != "claude-opus-5-6" {
		t.Fatalf("nothing blocked: %+v, %v", got, err)
	}
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedModels: []string{"claude-opus-5-6"}})
	if got, err := resolve(family); err != nil || got.ID != "claude-opus-5-5" || got.Version != "5.5" || got.Choice != family {
		t.Fatalf("newest blocked: %+v, %v", got, err)
	}
	// Hand-picked: the newest, blocked or not.
	if got, err := o.ResolveModel(t.Context(), ModelRequest{Kind: "claude", Model: family}); err != nil || got.ID != "claude-opus-5-6" {
		t.Fatalf("a person's family: %+v, %v", got, err)
	}
	var gone *PreferenceError
	if _, err := resolve("opus"); !errors.As(err, &gone) || gone.Refusals[0].Reason != RefusedUnknownModel {
		t.Fatalf("an alias of it: %v", err)
	}

	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedModels: []string{"claude-opus-5-6", "claude-opus-5-5"}})
	_, err := resolve(family)
	if !errors.As(err, &gone) || !errors.Is(err, ErrConflict) || len(gone.Refusals) != 2 {
		t.Fatalf("every version blocked: %v", err)
	}
	for _, r := range gone.Refusals {
		if r.Reason != RefusedModel || r.Block == nil || r.Block.Scope != model.PreferenceEverywhere {
			t.Errorf("refusal %+v", r)
		}
	}
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}})
	if _, err := resolve(family); !errors.As(err, &gone) || gone.Refusals[0].Reason != RefusedFamily {
		t.Fatalf("family blocked: %v", err)
	}
}

// With nothing left the answer says of every candidate what removed it.
func TestNothingLeftSaysWhy(t *testing.T) {
	o, project, lead := preferenceTest(t)
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedPlans: []model.UsagePlan{planClaude}})
	setPreferences(t, o, chatOwner, model.PreferenceAgent, lead.ID, model.ModelPreferences{BlockedFamilies: []string{"gpt-sol"}})
	if err := o.SetProjectCostPolicy(t.Context(), project.ID, 1, model.ProjectCostPolicy{AllowedAgentKinds: []string{"claude", "codex"}}); err != nil {
		t.Fatal(err)
	}
	e := effective(t, o, chatOwner, project.ID, lead.ID)
	candidates := []AgentCandidate{
		{Kind: "claude", Model: "claude-opus-5-6"}, {Kind: "codex", Model: "gpt-6.2-sol"}, {Kind: "agy", Model: "gemini-3-pro"},
	}
	left, err := e.Usable(candidates)
	var none *PreferenceError
	if left != nil || !errors.As(err, &none) || !errors.Is(err, ErrConflict) {
		t.Fatalf("usable %v, %v", left, err)
	}
	var why []string
	for _, r := range none.Refusals {
		why = append(why, r.Reason)
	}
	if !slices.Equal(why, []string{RefusedSubscription, RefusedFamily, RefusedProjectPolicy}) {
		t.Fatalf("reasons %v", why)
	}
	for _, want := range []string{"in your settings for all work", "in your settings for this agent", "the project's policy does not allow the agy agent"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err, want)
		}
	}
	left, err = e.Usable(append(candidates, AgentCandidate{Kind: "codex", Model: "gpt-6.1-terra"}))
	if err != nil || len(left) != 1 || left[0].Model != "gpt-6.1-terra" {
		t.Fatalf("one left: %v, %v", left, err)
	}
	if _, err := e.Usable(nil); !errors.As(err, &none) || err.Error() == "" {
		t.Fatalf("no candidates: %v", err)
	}
}

// What a removed account, project or agent leaves behind widens nothing and
// keeps the settings readable and editable.
func TestPreferencesOfWhatIsGone(t *testing.T) {
	o, project, lead := preferenceTest(t)
	ctx := t.Context()
	work := addTestClaudeAccount(t, o, "Work")
	planWork := model.UsagePlan{Kind: "claude", Account: work.ID}
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		Plans: []model.UsagePlan{planWork, planCodex}, BlockedPlans: []model.UsagePlan{planClaude}})
	setPreferences(t, o, chatOwner, model.PreferenceProject, project.ID, model.ModelPreferences{BlockedPlans: []model.UsagePlan{planWork}})
	setPreferences(t, o, chatOwner, model.PreferenceAgent, lead.ID, model.ModelPreferences{Plans: []model.UsagePlan{planCodex}})

	if err := o.DeleteClaudeAccount(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	e := effective(t, o, chatOwner, project.ID, "")
	if !slices.Equal(e.Plans, []model.UsagePlan{planCodex}) || len(e.Blocks) != 2 || e.Check(AgentCandidate{Kind: "claude", Model: "opus"}) == nil {
		t.Fatalf("after the account: %+v", e)
	}
	// The entry may stay when something else changes, and cannot be added.
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		Plans: []model.UsagePlan{planCodex, planWork}, BlockedPlans: []model.UsagePlan{planClaude}})
	in := model.ModelPreferences{PreferenceScope: model.PreferenceScope{Scope: model.PreferenceAgent, ID: lead.ID}, Revision: 1, Plans: []model.UsagePlan{planWork}}
	if _, err := o.SetModelPreferences(ctx, chatOwner, in, everyProject); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrNotFound) {
		t.Fatalf("a new entry for a removed account: %v", err)
	}

	if err := o.DeleteThreadAgent(ctx, chatOwner, lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	e = effective(t, o, chatOwner, project.ID, lead.ID)
	if !slices.Equal(e.Plans, []model.UsagePlan{planCodex}) || e.PlansScope.Scope != model.PreferenceEverywhere || e.planBlock(planClaude) == nil {
		t.Fatalf("after the project and agent: %+v", e)
	}
	v, err := o.ModelPreferences(ctx, chatOwner, everyProject)
	if err != nil || len(v.Settings) != 1 || len(v.Settings[0].Plans) != 2 {
		t.Fatalf("settings page: %+v, %v", v, err)
	}
}

// The settings are one person's: another, and work of nobody in particular,
// get nothing of them.
func TestPreferencesArePersonal(t *testing.T) {
	o, project, _ := preferenceTest(t)
	block := model.ModelPreferences{BlockedPlans: []model.UsagePlan{planClaude}}
	setPreferences(t, o, model.ActorOperator, model.PreferenceEverywhere, "", block)
	if owner, err := o.preferenceOwner(t.Context(), ""); err != nil || owner != model.ActorOperator {
		t.Fatalf("without accounts: %q, %v", owner, err)
	}
	ann := addAccount(t, o, "ann", "operator", "correct horse battery")
	bob := addAccount(t, o, "bob", "operator", "correct horse battery")
	if owner, err := o.preferenceOwner(t.Context(), ""); err != nil || owner != "" {
		t.Fatalf("with accounts: %q, %v", owner, err)
	}
	setPreferences(t, o, ann.ID, model.PreferenceProject, project.ID, model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}})
	opus := AgentCandidate{Kind: "claude", Model: "claude-opus-5-6"}
	for owner, want := range map[string]string{ann.ID: RefusedFamily, bob.ID: "", "": "", model.ActorOperator: RefusedSubscription} {
		got := ""
		if r := effective(t, o, owner, project.ID, "").Check(opus); r != nil {
			got = r.Reason
		}
		if got != want {
			t.Errorf("%q: refused with %q, want %q", owner, got, want)
		}
	}
	if v, err := o.ModelPreferences(t.Context(), bob.ID, everyProject); err != nil || len(v.Settings) != 0 {
		t.Fatalf("bob sees %+v, %v", v, err)
	}
	// A run token has no owner: it neither reads nor writes them.
	if _, err := o.ModelPreferences(t.Context(), "", everyProject); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("read without a person: %v", err)
	}
	if _, err := o.SetModelPreferences(t.Context(), "", block, everyProject); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("write without a person: %v", err)
	}
	// Another person's agent is none of theirs.
	mine, err := o.CreateThreadAgent(t.Context(), ann.ID, ThreadAgentInput{Name: "Mine"}, everyProject)
	if err != nil {
		t.Fatal(err)
	}
	block.PreferenceScope = model.PreferenceScope{Scope: model.PreferenceAgent, ID: mine.ID}
	if _, err := o.SetModelPreferences(t.Context(), bob.ID, block, everyProject); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another person's agent: %v", err)
	}
}

func TestSetModelPreferencesChecksItsInput(t *testing.T) {
	o, project, _ := preferenceTest(t)
	nobody := SourceReader{Reaches: func(string) bool { return false }}
	scope := func(s, id string) model.PreferenceScope { return model.PreferenceScope{Scope: s, ID: id} }
	for name, tc := range map[string]struct {
		in     model.ModelPreferences
		reader SourceReader
		want   error
	}{
		"unknown scope":     {model.ModelPreferences{PreferenceScope: scope("team", "")}, everyProject, ErrInvalid},
		"id without use":    {model.ModelPreferences{PreferenceScope: scope("everywhere", "x")}, everyProject, ErrInvalid},
		"project unnamed":   {model.ModelPreferences{PreferenceScope: scope("project", "")}, everyProject, ErrInvalid},
		"project gone":      {model.ModelPreferences{PreferenceScope: scope("project", "prj_none")}, everyProject, ErrLinkNotFound},
		"project not mine":  {model.ModelPreferences{PreferenceScope: scope("project", project.ID)}, nobody, ErrLinkNotFound},
		"agent gone":        {model.ModelPreferences{PreferenceScope: scope("agent", "tag_none")}, everyProject, ErrNotFound},
		"not a family":      {model.ModelPreferences{PreferenceScope: scope("everywhere", ""), Families: []string{"Claude Opus"}}, everyProject, ErrInvalid},
		"family as a model": {model.ModelPreferences{PreferenceScope: scope("everywhere", ""), BlockedModels: []string{"claude-opus,newest"}}, everyProject, ErrInvalid},
		"alias as a model":  {model.ModelPreferences{PreferenceScope: scope("everywhere", ""), BlockedModels: []string{"opus"}}, everyProject, ErrInvalid},
		"stale":             {model.ModelPreferences{PreferenceScope: scope("everywhere", ""), Revision: 3}, everyProject, ErrModelPreferencesChanged},
	} {
		if _, err := o.SetModelPreferences(t.Context(), chatOwner, tc.in, tc.reader); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	got, err := o.SetModelPreferences(t.Context(), chatOwner, model.ModelPreferences{
		PreferenceScope: scope("everywhere", ""), Plans: []model.UsagePlan{{Kind: "claude"}, planClaude},
		BlockedModels: []string{"claude-agent/claude-opus-5-5", "claude-opus-5-5[1m]"},
	}, everyProject)
	if err != nil || !slices.Equal(got.Plans, []model.UsagePlan{planClaude}) || !slices.Equal(got.BlockedModels, []string{"claude-opus-5-5"}) {
		t.Fatalf("spellings: %+v, %v", got, err)
	}
}

// A model a subtask block names is an agent's pick and is held to the blocks
// of the person the work runs for; the parent's own model is passed on.
func TestSubtaskNamingABlockedModel(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	noManagedSettings(t, o)
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5", "sonnet 5.6", "haiku 5.5")
	setPreferences(t, o, chatOwner, model.PreferenceProject, project.ID, model.ModelPreferences{
		BlockedPlans: []model.UsagePlan{planClaude}, BlockedFamilies: []string{"claude-haiku"}, BlockedModels: []string{"claude-opus-5-6"}})
	// The person picked a blocked model on a blocked subscription.
	parent := startedTask(t, o, CreateTaskInput{Title: "Lead", Prompt: "lead the work", ProjectID: project.ID, AgentKind: "claude",
		AgentModel: strp("claude-haiku-5-5")})
	runID := "run_" + parent.ID
	o.captureSubtasks(t.Context(), parent.ID, runID,
		subtaskBlock("agent: claude\nkey: own", "Review the delete endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: free\nmodel: claude-sonnet-5-6", "Review the import endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: family\nmodel: claude-opus,newest", "Review the export endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: named\nmodel: haiku", "Review the first endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: pinned\nmodel: claude-opus-5-6[1m]", "Review the second endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: alias\nmodel: opus", "Review the third endpoint diff."))
	list, err := o.st.ListSubtasks(t.Context(), parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range list {
		got[s.SubtaskKey] = s.AgentModel
	}
	if len(got) != 3 || got["own"] != "claude-haiku-5-5" || got["free"] != "claude-sonnet-5-6" || got["family"] != "claude-opus-5-5" {
		t.Fatalf("subtasks %v", got)
	}
	conversation := runMessages(t, o, runID)
	for _, want := range []string{
		`"named": Haiku is blocked in your settings for this project`,
		`"pinned": Opus 5.6 is blocked in your settings for this project`,
		`"alias": opus does not say which version would run, and Opus 5.6 is blocked in your settings for this project`,
	} {
		if !strings.Contains(conversation, want) {
			t.Errorf("conversation lacks %q:\n%s", want, conversation)
		}
	}
}

// The same holds for what an agent names over the API, in a task and in
// anything stored for later; a person names what they want.
func TestAgentNamingABlockedModelOverTheAPI(t *testing.T) {
	o, project, backend, _ := newSubtaskTest(t)
	noManagedSettings(t, o)
	ctx := t.Context()
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		BlockedPlans: []model.UsagePlan{planCodex}, BlockedFamilies: []string{"claude-haiku"}})
	own := startedTask(t, o, CreateTaskInput{Prompt: "lead the work", ProjectID: project.ID, AgentKind: "claude"})
	agent := AgentCaller(own.ID)
	haiku := CreateTaskInput{Prompt: "Do it.", ProjectID: project.ID, AgentKind: "claude", AgentModel: strp("haiku"), Autostart: boolp(false)}

	queued, err := o.CreateTaskAs(ctx, Human, haiku)
	if err != nil {
		t.Fatalf("a person's pick: %v", err)
	}
	setAgent(t, o, backend.ID, func(p *model.AgentProfile) { p.AgentModel = "haiku" })
	// A stored choice of a person works for an agent too.
	if v, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{Prompt: "Do it.", ProjectID: project.ID, kept: keptOf(t, o, backend.ID), Autostart: boolp(false)}); err != nil || v.AgentModel != "haiku" {
		t.Fatalf("through kept settings: %+v, %v", v, err)
	}
	if v, err := o.FollowUpAs(ctx, agent, queued.ID, FollowupInput{Prompt: "More."}); err != nil || v.AgentModel != "haiku" {
		t.Fatalf("a follow-up: %+v, %v", v, err)
	}

	codex := haiku
	codex.AgentKind, codex.AgentModel = "codex", nil
	schedule := ScheduleInput{Name: strp("Nightly"), Prompt: strp("Check."), IntervalMinutes: intp(60), AgentKind: strp("claude"), AgentModel: strp("haiku")}
	for name, act := range map[string]func(c Caller) error{
		"task":         func(c Caller) error { _, err := o.CreateTaskAs(ctx, c, haiku); return err },
		"subscription": func(c Caller) error { _, err := o.CreateTaskAs(ctx, c, codex); return err },
		"edit": func(c Caller) error {
			_, err := o.EditTaskAs(ctx, c, queued.ID, EditTaskInput{AgentModel: strp("claude-haiku-5-5")})
			return err
		},
		"template": func(c Caller) error {
			_, err := o.CreateTemplateAs(ctx, c, project.ID, TemplateInput{Name: strp("T " + c.TaskID), Prompt: strp("Do."), AgentKind: strp("claude"), AgentModel: strp("haiku")})
			return err
		},
		"schedule": func(c Caller) error { _, err := o.CreateScheduleAs(ctx, c, project.ID, schedule); return err },
	} {
		var refused *PreferenceError
		if err := act(agent); !errors.As(err, &refused) {
			t.Errorf("%s by an agent: %v", name, err)
		}
		if err := act(Human); err != nil {
			t.Errorf("%s by a person: %v", name, err)
		}
	}
}

// A person may still pick a blocked model and subscription by hand, and it
// starts as picked; the menu marks it.
func TestHandPickedBlockedModelStarts(t *testing.T) {
	o, _, fake := newPhase3Test(t, nil)
	noManagedSettings(t, o)
	ctx := context.Background()
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5", "sonnet 5.6")
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		BlockedPlans: []model.UsagePlan{planClaude}, BlockedFamilies: []string{"claude-sonnet"}, BlockedModels: []string{"claude-opus-5-6"}})
	for i, tc := range []struct{ choice, runs string }{
		{"claude-opus-5-6", "claude-opus-5-6"}, {"claude-opus,newest", "claude-opus-5-6"}, {"sonnet", "sonnet"},
	} {
		task := createModelTask(t, o, "claude", tc.choice, false)
		if _, err := o.StartTask(ctx, task.ID); err != nil {
			t.Fatalf("start %s: %v", tc.choice, err)
		}
		if got := argModel(fake.startArgs()[i]); got != tc.runs {
			t.Errorf("%s started %q, want %q", tc.choice, got, tc.runs)
		}
	}

	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		BlockedFamilies: []string{"claude-sonnet"}, BlockedModels: []string{"claude-opus-5-6"}})
	blocked := func(owner string) (out []string) {
		menu, err := o.AgentModelsFor(ctx, AgentModelsQuery{Kind: "claude", Owner: owner})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range menu.Models {
			if m.Blocked != nil {
				out = append(out, m.Key+" "+m.Blocked.Kind)
			}
		}
		for _, f := range menu.Families {
			if f.Blocked != nil {
				out = append(out, f.Choice+" "+f.Blocked.Kind)
			}
		}
		return out
	}
	want := []string{"claude-opus-5-6 model", "claude-sonnet-5-6 family", "claude-opus,newest model", "claude-sonnet,newest family"}
	if got := blocked(chatOwner); !slices.Equal(got, want) {
		t.Errorf("marked %q, want %q", got, want)
	}
	// The marks are the asker's: the cached menu carries none.
	if got := blocked(""); len(got) != 0 {
		t.Errorf("marked for nobody: %q", got)
	}

	// A blocked subscription is one mark on its menu, not one on each model.
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		BlockedPlans: []model.UsagePlan{planClaude}, BlockedModels: []string{"claude-opus-5-6"}})
	want = []string{"claude-opus-5-6 model", "claude-opus,newest model"}
	if got := blocked(chatOwner); !slices.Equal(got, want) {
		t.Errorf("with the subscription blocked, marked %q, want %q", got, want)
	}
	menu, err := o.AgentModelsFor(ctx, AgentModelsQuery{Kind: "claude", Owner: chatOwner})
	if err != nil {
		t.Fatal(err)
	}
	if menu.Blocked == nil || menu.Blocked.Plan == nil || *menu.Blocked.Plan != planClaude {
		t.Errorf("the menu names %+v as blocked, want the subscription it runs on", menu.Blocked)
	}
}

// With the default Claude account the only one, Agent chat refuses to run
// when the person blocked it for all work or for the thread's agent.
func TestChatRefusesABlockedSubscription(t *testing.T) {
	o, _, lead := preferenceTest(t)
	ctx := t.Context()
	asked := 0
	o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) {
		asked++
		return "Hello.", nil, nil
	}
	plain := testThread(t, o)
	with, err := o.CreateThreadFor(ctx, chatOwner, "Week", lead.ID, everyProject)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(thread, client string) error {
		_, err := o.StartThreadTurn(ctx, chatOwner, thread, client, "Hello?", 0)
		if err == nil {
			settledThread(t, o, thread)
		}
		return err
	}
	block := model.ModelPreferences{BlockedPlans: []model.UsagePlan{planClaude}, BlockedFamilies: []string{"claude-opus"}}
	setPreferences(t, o, chatOwner, model.PreferenceAgent, lead.ID, block)
	var refused *PreferenceError
	if err := ask(with.ID, "a"); !errors.As(err, &refused) || refused.Refusals[0].Block.Scope != model.PreferenceAgent ||
		!strings.Contains(err.Error(), "for this agent") {
		t.Fatalf("the agent's block: %v", err)
	}
	if err := ask(plain, "b"); err != nil {
		t.Fatalf("another thread: %v", err)
	}
	// A blocked family leaves the others (thread_choice_test.go).
	setPreferences(t, o, chatOwner, model.PreferenceAgent, lead.ID, model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}})
	if err := ask(with.ID, "c"); err != nil {
		t.Fatalf("only a family blocked: %v", err)
	}
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", block)
	if err := ask(plain, "d"); !errors.As(err, &refused) || refused.Refusals[0].Block.Scope != model.PreferenceEverywhere {
		t.Fatalf("the block for all work: %v", err)
	}
	if asked != 2 {
		t.Errorf("the model was asked %d times, want 2", asked)
	}

	// A due schedule says so instead of waiting for a slot.
	s := addSchedule(t, o, chatOwner, plain, weeklyInput())
	dueAt(t, o, chatOwner, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, o, chatOwner, s); got.LastRun.Failure != model.AgentSkipBlocked || got.Failures != 1 {
		t.Fatalf("schedule: %+v", got.LastRun)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.turnSlots != 0 {
		t.Errorf("%d slots still taken", o.turnSlots)
	}
}
