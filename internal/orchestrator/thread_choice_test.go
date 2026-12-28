package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// choiceWorld is an Agent chat with a fake model that records what each step
// ran on, a default Claude account and a second one, "Work", with a config
// folder of its own.
type choiceWorld struct {
	o    *Orchestrator
	st   *store.Store
	lead *model.ThreadAgent
	work model.ClaudeAccount

	mu     sync.Mutex
	ran    []string
	inputs [][]turnText
}

// withoutCodex keeps Codex out of what a chat can run on, whatever this machine
// has installed; withCodex adds it.
func withoutCodex(o *Orchestrator) {
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "opencode", "agy"} })
}

func newChoiceWorld(t *testing.T) *choiceWorld {
	t.Helper()
	o, _, lead := preferenceTest(t)
	withoutCodex(o)
	w := &choiceWorld{o: o, st: o.st, lead: lead}
	w.work = w.account(t, "Work")
	o.turns.run = func(ctx context.Context, h []turnText, _ func(string)) (string, *model.Usage, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.ran = append(w.ran, ranOn(&chatRunFrom(ctx).ran))
		w.inputs = append(w.inputs, h)
		if strings.Contains(h[len(h)-1].Content, "report") {
			return wellFormed, nil, nil
		}
		return fmt.Sprintf("answer %d", len(w.ran)), nil, nil
	}
	return w
}

// account adds a Claude account signed in through its own config folder.
func (w *choiceWorld) account(t *testing.T, label string) model.ClaudeAccount {
	t.Helper()
	dir := t.TempDir()
	signInFolder(t, dir, "sk-ant-oat01-folder-"+strings.ToLower(label), time.Now().Add(time.Hour))
	a, err := w.o.CreateClaudeAccount(t.Context(), ClaudeAccountInput{Label: label, ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return *a
}

func signInFolder(t *testing.T, dir, token string, expires time.Time) {
	t.Helper()
	creds := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":"sk-ant-ort01-never-read","expiresAt":%d}}`, token, expires.UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, claudeCredentialsName), []byte(creds), 0600); err != nil {
		t.Fatal(err)
	}
}

// ranOn is a run as "account label/model/effort".
func ranOn(r *model.ChatRun) string {
	if r == nil {
		return "nothing"
	}
	return r.AccountLabel + "/" + r.Model + "/" + r.Effort
}

func claudeChoice(account, mdl, effort string) model.ChatChoice {
	return model.ChatChoice{Kind: "claude", Account: account, Model: mdl, Effort: effort}
}

func (w *choiceWorld) choose(t *testing.T, thread string, c model.ChatChoice) {
	t.Helper()
	if _, err := w.o.UpdateThread(t.Context(), chatOwner, thread, ThreadPatch{Choice: &c}); err != nil {
		t.Fatalf("choose %+v: %v", c, err)
	}
}

// ask runs one turn and returns its opener.
func (w *choiceWorld) ask(t *testing.T, thread, question string) (model.AgentMessage, error) {
	t.Helper()
	m, err := w.o.StartThreadTurn(t.Context(), chatOwner, thread, newID("c_"), question, 0)
	if err != nil {
		return m, err
	}
	for _, got := range settledThread(t, w.o, thread) {
		if got.Seq == m.Seq {
			return got, nil
		}
	}
	t.Fatal("the turn is gone")
	return m, nil
}

// expect asks and fails unless the turn ran on want, also as recorded.
func (w *choiceWorld) expect(t *testing.T, thread, question, want string) model.AgentMessage {
	t.Helper()
	m, err := w.ask(t, thread, question)
	if err != nil {
		t.Fatalf("%s: %v", question, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if got := w.ran[len(w.ran)-1]; got != want || ranOn(m.Run) != want {
		t.Fatalf("%s ran on %s, recorded %s; want %s", question, got, ranOn(m.Run), want)
	}
	return m
}

// choiceCode is what refused a turn: a ChatChoiceError's code, or a block.
func choiceCode(err error) string {
	if code := chatSkip(err); code != "" {
		return code
	}
	return fmt.Sprint(err)
}

func (w *choiceWorld) refuse(t *testing.T, thread, code, words string) {
	t.Helper()
	before := len(w.ran)
	_, err := w.ask(t, thread, "refused?")
	if choiceCode(err) != code || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), words) {
		t.Fatalf("refused with %q (%v), want %q saying %q", choiceCode(err), err, code, words)
	}
	if len(w.ran) != before {
		t.Fatal("a refused turn ran")
	}
}

// Account, model and effort change between turns; the thread keeps its
// history, and each reply its own record.
func TestChatChoiceChangesBetweenTurns(t *testing.T) {
	w := newChoiceWorld(t)
	id := testThread(t, w.o)
	w.expect(t, id, "first", "Default//")
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus-5-5", "high"))
	w.expect(t, id, "second", "Work/claude-opus-5-5/high")
	w.choose(t, id, claudeChoice("", "claude-sonnet,newest", ""))
	w.expect(t, id, "third", "Default/claude-sonnet-5-6/")
	want := []turnText{{"user", "first"}, {"assistant", "answer 1"}, {"user", "second"}, {"assistant", "answer 2"}, {"user", "third"}}
	if got := w.inputs[2]; !slices.Equal(got, want) {
		t.Fatalf("history %+v, want %+v", got, want)
	}

	// A family follows a newer version; an exact version stays where it was
	// put, and is refused once the account no longer offers it.
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus,newest", ""))
	w.expect(t, id, "family", "Work/claude-opus-5-6/")
	pinned := testThread(t, w.o)
	w.choose(t, pinned, claudeChoice(w.work.ID, "claude-opus-5-5", ""))
	w.o.modelCatalog = claudeCatalog(t, "opus 5.7", "opus 5.6", "opus 5.5", "sonnet 5.6")
	w.expect(t, id, "newer", "Work/claude-opus-5-7/")
	w.expect(t, pinned, "pinned", "Work/claude-opus-5-5/")
	w.o.modelCatalog = claudeCatalog(t, "opus 5.7", "opus 5.6", "sonnet 5.6")
	w.refuse(t, pinned, model.AgentSkipModelGone, "Work")

	// Clearing goes back to what holds without a choice.
	w.choose(t, id, model.ChatChoice{})
	w.expect(t, id, "cleared", "Default//")

	// Older replies carry no record, and nobody guesses one.
	v, err := w.o.GetThread(t.Context(), chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := ranOn(v.Messages[2].Run); got != "Work/claude-opus-5-5/high" {
		t.Errorf("the second turn's record became %s", got)
	}
	for _, m := range v.Messages {
		if m.Role == "assistant" && m.Run != nil {
			t.Errorf("the record belongs on the opener, not on reply %d", m.Seq)
		}
	}
}

// A retry runs on the choice as it is now, and a repeated request returns
// the turn it made whatever happened to the choice since.
func TestChatChoiceRetry(t *testing.T) {
	w := newChoiceWorld(t)
	id := testThread(t, w.o)
	run := w.o.turns.run
	w.o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
		return "", nil, errTurnCredentials
	}
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus-5-6", ""))
	m, err := w.o.StartThreadTurn(t.Context(), chatOwner, id, "one", "question", 0)
	if err != nil {
		t.Fatal(err)
	}
	failed := settledThread(t, w.o, id)[0]
	if failed.Failure != "credentials_unavailable" || ranOn(failed.Run) != "Work/claude-opus-5-6/" {
		t.Fatalf("failed as %q on %s", failed.Failure, ranOn(failed.Run))
	}
	w.o.turns.run = run
	w.choose(t, id, claudeChoice(DefaultClaudeAccountID, "claude-haiku,newest", "low"))
	w.expect(t, id, "question", "Default/claude-haiku-5-5/low")

	setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedFamilies: []string{"claude-haiku"}})
	again, err := w.o.StartThreadTurn(t.Context(), chatOwner, id, "one", "question", 0)
	if err != nil || again.Seq != m.Seq {
		t.Fatalf("a repeated request: turn %d, %v; want turn %d", again.Seq, err, m.Seq)
	}
}

// The thread's own choice wins over its agent's, and the agent's over none.
func TestChatChoiceDefaults(t *testing.T) {
	w := newChoiceWorld(t)
	ctx := t.Context()
	with, err := w.o.CreateThreadFor(ctx, chatOwner, "Week", w.lead.ID, everyProject)
	if err != nil {
		t.Fatal(err)
	}
	plain := testThread(t, w.o)
	lead, builtin := claudeChoice(w.work.ID, "claude-opus-5-6", "max"), claudeChoice("", "claude-haiku,newest", "")
	if _, err := w.o.UpdateThreadAgent(ctx, chatOwner, w.lead.ID, ThreadAgentPatch{Choice: &lead}, everyProject); err != nil {
		t.Fatal(err)
	}
	if b, err := w.o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{Choice: &builtin}); err != nil ||
		b.Autonomy != model.AutonomyManage || b.Choice.Account != DefaultClaudeAccountID {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	w.expect(t, with.ID, "the agent's", "Work/claude-opus-5-6/max")
	w.expect(t, plain, "the built-in one's", "Default/claude-haiku-5-5/")
	w.choose(t, with.ID, claudeChoice("", "claude-sonnet-5-6", ""))
	w.expect(t, with.ID, "its own", "Default/claude-sonnet-5-6/")

	for name, c := range map[string]model.ChatChoice{
		"another kind": {Kind: "opencode", Model: "gpt-5"}, "no kind": {Account: w.work.ID}, "effort": claudeChoice("", "", "ultra"),
	} {
		if _, err := w.o.UpdateThread(ctx, chatOwner, plain, ThreadPatch{Choice: &c}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]model.ChatChoice{
		model.AgentSkipModelGone:      claudeChoice("", "claude-opus-4-9", ""),
		model.AgentSkipAccountRemoved: claudeChoice("cacct_missing", "", ""),
	} {
		if _, err := w.o.UpdateThread(ctx, chatOwner, plain, ThreadPatch{Choice: &c}); choiceCode(err) != name {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := w.o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{Choice: &c}); choiceCode(err) != name {
			t.Errorf("built-in, %s: %v", name, err)
		}
	}
	w.expect(t, plain, "kept", "Default/claude-haiku-5-5/")
}

// What stops a choice after it was made is said, never worked around.
func TestChatChoiceStopsWorking(t *testing.T) {
	w := newChoiceWorld(t)
	id := testThread(t, w.o)
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus-5-6", ""))
	block := func(p model.ModelPreferences) {
		t.Helper()
		setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", p)
	}
	block(model.ModelPreferences{BlockedModels: []string{"claude-opus-5-6"}})
	w.refuse(t, id, model.AgentSkipModelBlocked, "Opus 5.6")
	block(model.ModelPreferences{BlockedPlans: []model.UsagePlan{{Kind: "claude", Account: w.work.ID}}})
	w.refuse(t, id, model.AgentSkipBlocked, "Work")
	block(model.ModelPreferences{BlockedModels: []string{"claude-opus-5-6"}})
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus,newest", ""))
	w.expect(t, id, "the family passes over a blocked version", "Work/claude-opus-5-5/")
	block(model.ModelPreferences{})
	if err := w.o.DeleteClaudeAccount(t.Context(), w.work.ID); err != nil {
		t.Fatal(err)
	}
	w.refuse(t, id, model.AgentSkipAccountRemoved, "removed")

	// The thread still opens, with what it kept.
	v, err := w.o.GetThread(t.Context(), chatOwner, id)
	if err != nil || v.Choice.Account != w.work.ID || ranOn(v.Messages[0].Run) != "Work/claude-opus-5-5/" {
		t.Fatalf("%+v, %v", v, err)
	}
	w.o.mu.Lock()
	defer w.o.mu.Unlock()
	if w.o.turnSlots != 0 {
		t.Errorf("%d slots still taken", w.o.turnSlots)
	}
}

// Without a choice, blocks move a turn to what the person prefers and never
// to an account that costs money.
func TestAutomaticChatChoice(t *testing.T) {
	w := newChoiceWorld(t)
	workPlan := model.UsagePlan{Kind: "claude", Account: w.work.ID}
	id := testThread(t, w.o)
	for _, c := range []struct {
		name  string
		prefs model.ModelPreferences
		want  string
	}{
		{"nothing set", model.ModelPreferences{}, "Default//"},
		{"an order alone changes nothing", model.ModelPreferences{Plans: []model.UsagePlan{workPlan}, Families: []string{"claude-opus"}}, "Default//"},
		{"a family blocked", model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}}, "Default/claude-sonnet-5-6/"},
		{"its preferred family", model.ModelPreferences{Families: []string{"claude-haiku"}, BlockedFamilies: []string{"claude-opus"}}, "Default/claude-haiku-5-5/"},
		{"a family and account blocked", model.ModelPreferences{BlockedPlans: []model.UsagePlan{planClaude}, BlockedFamilies: []string{"claude-sonnet"}}, "Work/claude-opus-5-6/"},
		{"the account blocked", model.ModelPreferences{BlockedPlans: []model.UsagePlan{planClaude}}, "Work//"},
	} {
		setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", c.prefs)
		w.expect(t, id, c.name, c.want)
	}

	// An API key is never the answer, unless the person chose it.
	if _, err := w.o.SetAgentLogin(t.Context(), AgentLoginInput{Kind: "claude", Account: w.work.ID, Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	w.refuse(t, id, model.AgentSkipBlocked, "costs money per turn")
	w.choose(t, id, claudeChoice(w.work.ID, "", ""))
	w.expect(t, id, "chosen", "Work//")
	// The default account stays what it was, also when a key pays for it.
	setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{})
	if _, err := w.o.SetAgentLogin(t.Context(), AgentLoginInput{Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	w.expect(t, testThread(t, w.o), "the default one", "Default//")
}

// Reports and scheduled runs use the thread's choice. A schedule whose
// choice stopped working is skipped, says why and counts.
func TestChatChoiceInReportsAndSchedules(t *testing.T) {
	w := newChoiceWorld(t)
	ctx := t.Context()
	id := testThread(t, w.o)
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus-5-6", "high"))
	w.expect(t, id, "question", "Work/claude-opus-5-6/high")
	r, _, err := w.o.CreateReport(ctx, chatOwner, id, "r1")
	if err != nil {
		t.Fatal(err)
	}
	got := settledReport(t, w.o, id, r.ID)
	if got.Revision == nil || len(got.History) != 1 || ranOn(got.History[0].Run) != "Work/claude-opus-5-6/high" {
		t.Fatalf("report %+v", got)
	}

	s := addSchedule(t, w.o, chatOwner, id, weeklyInput())
	fire := func() *model.AgentSchedule {
		t.Helper()
		dueAt(t, w.o, chatOwner, s, time.Now().Add(-time.Second))
		w.o.runDueAgentSchedules(ctx)
		return ranSchedule(t, w.o, chatOwner, s)
	}
	if got := fire(); got.LastRun.State != model.TurnCompleted || w.ran[len(w.ran)-1] != "Work/claude-opus-5-6/high" {
		t.Fatalf("scheduled on %s: %+v", w.ran[len(w.ran)-1], got.LastRun)
	}
	for i, c := range []struct {
		want  string
		spoil func()
	}{
		{model.AgentSkipModelBlocked, func() {
			setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}})
		}},
		{model.AgentSkipModelGone, func() {
			setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{})
			w.o.modelCatalog = claudeCatalog(t, "opus 5.7")
		}},
	} {
		c.spoil()
		got := fire()
		if got.LastRun.Failure != c.want || got.Failures != i+1 {
			t.Fatalf("run %+v with %d failures, want %s", got.LastRun, got.Failures, c.want)
		}
		if title, line := scheduledTurnText(store.EndedScheduledTurn{State: model.TurnFailed, Failure: c.want}); title != "A scheduled Agent run was skipped" || line == "" {
			t.Errorf("%s reads %q, %q", c.want, title, line)
		}
	}
	msgs := settledThread(t, w.o, id)
	if m := msgs[len(msgs)-1]; m.Run != nil {
		t.Errorf("a skipped run says it ran on %s", ranOn(m.Run))
	}
}

// Chat lets a person use no Claude account that Work does not.
func TestChatChoiceFollowsWorkAccounts(t *testing.T) {
	w := newChoiceWorld(t)
	ctx := t.Context()
	atlas, orbit := createTestProject(t, w.o, "Atlas two", t.TempDir()), createTestProject(t, w.o, "Orbit", t.TempDir())
	allow := func(p *model.Project, accounts ...string) {
		t.Helper()
		_, revision, err := w.st.ProjectCostPolicy(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.o.SetProjectCostPolicy(ctx, p.ID, revision, model.ProjectCostPolicy{AllowedClaudeAccounts: accounts}); err != nil {
			t.Fatal(err)
		}
	}
	person := func(name, role string, limited bool, grants ...model.ProjectGrant) string {
		t.Helper()
		all := !limited
		u, err := w.o.CreateUser(ctx, CreateUserInput{Username: name, Role: role, Password: name + "-password-1", AllProjects: &all, Projects: grants})
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	allow(atlas, DefaultClaudeAccountID)
	person("ada", userauth.RoleAdmin, false)
	operator := func(p *model.Project) model.ProjectGrant {
		return model.ProjectGrant{ProjectID: p.ID, Role: userauth.RoleOperator}
	}
	may := func(owner string) string {
		t.Helper()
		use, err := w.o.workAccounts(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range []model.ClaudeAccount{defaultClaudeAccount(), w.work} {
			if use("claude", a.ID) {
				out = append(out, a.Label)
			}
		}
		return strings.Join(out, " ")
	}
	bob := person("bob", userauth.RoleOperator, true, operator(atlas))
	for name, c := range map[string]struct{ owner, want string }{
		"the operator":                    {chatOwner, "Default Work"},
		"every project":                   {person("eve", userauth.RoleOperator, false), "Default Work"},
		"one project with a policy":       {bob, "Default"},
		"a second project without policy": {person("cas", userauth.RoleOperator, true, operator(atlas), operator(orbit)), "Default Work"},
		"only reads the open project": {person("dov", userauth.RoleOperator, true, operator(atlas),
			model.ProjectGrant{ProjectID: orbit.ID, Role: userauth.RoleViewer}), "Default"},
		"no project": {person("fay", userauth.RoleOperator, true), "Default"},
	} {
		if got := may(c.owner); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}

	th, err := w.o.CreateThread(ctx, bob, "Mine")
	if err != nil {
		t.Fatal(err)
	}
	work := claudeChoice(w.work.ID, "", "")
	if _, err := w.o.UpdateThread(ctx, bob, th.ID, ThreadPatch{Choice: &work}); choiceCode(err) != model.AgentSkipAccountNotAllowed {
		t.Fatalf("saved an account Work refuses: %v", err)
	}
	// Allowed when it was chosen, and not any more.
	allow(atlas, w.work.ID)
	if _, err := w.o.UpdateThread(ctx, bob, th.ID, ThreadPatch{Choice: &work}); err != nil {
		t.Fatal(err)
	}
	if pick := w.o.chatRunFor(ctx, bob, th.ID); pick.err != nil || pick.run.account.ID != w.work.ID {
		t.Fatalf("%+v", pick)
	}
	allow(atlas, DefaultClaudeAccountID)
	if pick := w.o.chatRunFor(ctx, bob, th.ID); choiceCode(pick.err) != model.AgentSkipAccountNotAllowed {
		t.Fatalf("%+v", pick)
	}
	choices, err := w.o.ChatChoices(ctx, bob, "", th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(choices.Accounts) != 1 || choices.Accounts[0].Account != DefaultClaudeAccountID ||
		choices.Thread.Problem == nil || choices.Thread.Problem.Code != model.AgentSkipAccountNotAllowed {
		t.Fatalf("%+v", choices)
	}
}

// The picker's list holds what can be chosen and nothing that is blocked,
// says what costs money, is full or needs a sign-in, and no more about an
// account than its label.
func TestChatChoicesList(t *testing.T) {
	w := newChoiceWorld(t)
	ctx := t.Context()
	key := w.account(t, "Key")
	if _, err := w.o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: key.ID, Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	gone := w.account(t, "Blocked")
	resets := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	usage := &fakeUsage{}
	usage.set(claudeUsage(w.work.ID, fullWindow(resets)))
	w.o.SetUsageSource(usage)
	setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{
		BlockedPlans: []model.UsagePlan{{Kind: "claude", Account: gone.ID}}, BlockedFamilies: []string{"claude-sonnet"}, BlockedModels: []string{"claude-opus-5-6"}})
	id := testThread(t, w.o)
	w.choose(t, id, claudeChoice(key.ID, "claude-opus,newest", "low"))
	got, err := w.o.ChatChoices(ctx, chatOwner, "", id)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, a := range got.Accounts {
		line := fmt.Sprintf("%s signed_in=%t per_turn=%t full=%t", a.Label, a.SignedIn, a.PerTurn, a.Full)
		for _, f := range a.Families {
			line += " " + f.Choice + "=" + f.Version
		}
		for _, m := range a.Models {
			line += " " + m.ID
		}
		lines = append(lines, line)
	}
	const models = " claude-opus,newest=5.5 claude-haiku,newest=5.5 claude-opus-5-5 claude-haiku-5-5"
	want := []string{
		"Default signed_in=false per_turn=false full=false" + models,
		"Key signed_in=true per_turn=true full=false" + models,
		"Work signed_in=true per_turn=false full=true" + models,
	}
	slices.Sort(lines)
	if !slices.Equal(lines, want) {
		t.Errorf("accounts\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for _, a := range got.Accounts {
		if a.Label == "Work" && (a.ResetsAt == nil || !a.ResetsAt.Equal(resets)) {
			t.Errorf("resets at %v, want %v", a.ResetsAt, resets)
		}
	}
	if ranOn(got.Thread.Run) != "Key/claude-opus-5-5/low" || !got.Thread.PerTurn || ranOn(got.Default.Run) != "Default/claude-opus-5-5/" {
		t.Errorf("thread %s, default %s", ranOn(got.Thread.Run), ranOn(got.Default.Run))
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{heldClaudeKey, w.work.ConfigDir, key.ConfigDir, "folder-"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the list carries %q", secret)
		}
	}
	if _, err := w.o.ChatChoices(ctx, chatOwner, w.lead.ID, id); !errors.Is(err, ErrInvalid) {
		t.Errorf("a thread with another agent: %v", err)
	}
	if _, err := w.o.ChatChoices(ctx, "usr_other", w.lead.ID, ""); err == nil {
		t.Error("another person's agent was listed")
	}
}

// fakeClaudeJail stands in for bubblewrap: it keeps what it was started with
// in the returned folder and answers as Claude Code would, with the
// credential in its reply.
func fakeClaudeJail(t *testing.T, o *Orchestrator) string {
	t.Helper()
	dir := t.TempDir()
	init := func(tools []string, servers any) string {
		return mustJSON(t, map[string]any{"type": "system", "subtype": "init", "model": "MODEL", "tools": tools, "mcp_servers": servers})
	}
	answer := init(claudeTools().Names(), []map[string]string{{"name": turnToolsServer, "status": "connected"}})
	search := init([]string{"WebSearch"}, []string{})
	script := `#!/bin/sh
n=0; while [ -e "` + dir + `/args.$n" ]; do n=$((n+1)); done
printf '%s\n' "$@" > "` + dir + `/args.$n"
cred="$ANTHROPIC_API_KEY$CLAUDE_CODE_OAUTH_TOKEN"
printf '%s' "$cred" > "` + dir + `/cred.$n"
/bin/cat > "` + dir + `/stdin.$n"
[ -e "` + dir + `/broken" ] && { echo "bwrap: refused with $cred" >&2; exit 1; }
m=claude-sonnet-5-6; p=; for a in "$@"; do [ "$p" = --model ] && m=$a; p=$a; done
line='` + answer + `'
case "$*" in *WebSearch*) line='` + search + `';; esac
echo "${line%%MODEL*}$m${line#*MODEL}"
echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"signed in with '"$cred"'"}}}'
echo '{"type":"result","subtype":"success","result":"signed in with '"$cred"'","stop_reason":"end_turn","usage":{"output_tokens":5}}'
`
	stub := filepath.Join(t.TempDir(), "bwrap")
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	old := bwrapPath
	t.Cleanup(func() { bwrapPath = old })
	bwrapPath = stub
	if _, err := chatSandbox("/bin/sh", answerStep); err != nil {
		t.Skip(err)
	}
	setConfig(o, noTaskScope)
	o.turns.run = o.runClaudeTurn
	return dir
}

// Each kind of sign-in runs the turn with the chosen account's credential,
// model and effort, and that credential shows up nowhere.
func TestChatSignsInWithTheChosenAccount(t *testing.T) {
	w := newChoiceWorld(t)
	ctx := t.Context()
	logs := captureLog(w.o)
	jail := fakeClaudeJail(t, w.o)
	held := func(label, method, value string) string {
		t.Helper()
		a, err := w.o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: label})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: a.ID, Method: method, Value: value}); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	read := func(name string, n int) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(jail, fmt.Sprintf("%s.%d", name, n)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const folder = "sk-ant-oat01-folder-work"
	secrets := []string{folder, heldClaudeToken, heldClaudeKey, "sk-ant-ort01-never-read"}
	id := testThread(t, w.o)
	n := 0
	for _, c := range []struct {
		name, account, cred, mdl, effort, reported string
	}{
		{"config folder", w.work.ID, folder, "claude-opus-5-6", "high", "claude-opus-5-6"},
		{"held token", held("Token", model.LoginOAuthToken, heldClaudeToken), heldClaudeToken, "", "", "claude-sonnet-5-6"},
		{"API key", held("Key", model.LoginAPIKey, heldClaudeKey), heldClaudeKey, "claude-haiku,newest", "", "claude-haiku-5-5"},
	} {
		w.choose(t, id, claudeChoice(c.account, c.mdl, c.effort))
		m, err := w.ask(t, id, c.name)
		if err != nil || m.State != model.TurnCompleted {
			t.Fatalf("%s: %+v, %v\n%s", c.name, m, err, logs)
		}
		args := strings.Split(read("args", n), "\n")
		value := func(flag string) string {
			if i := slices.Index(args, flag); i >= 0 {
				return args[i+1]
			}
			return ""
		}
		if got := read("cred", n); got != c.cred {
			t.Errorf("%s signed in with another credential", c.name)
		}
		wantModel := strings.TrimSuffix(c.mdl, "haiku,newest")
		if wantModel != c.mdl {
			wantModel = c.reported
		}
		if value("--model") != wantModel || value("--effort") != c.effort {
			t.Errorf("%s ran with --model %q --effort %q", c.name, value("--model"), value("--effort"))
		}
		if m.Run == nil || m.Run.Account != c.account || m.Run.Model != c.reported || m.Run.Effort != c.effort {
			t.Errorf("%s recorded %+v", c.name, m.Run)
		}
		for _, s := range secrets {
			if strings.Contains(read("args", n)+read("stdin", n), s) {
				t.Errorf("%s: a credential is in argv or on stdin", c.name)
			}
		}
		n++
	}

	// The search step keeps its low effort, on the thread's model.
	on := true
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus-5-6", "max"))
	if _, err := w.o.UpdateThread(ctx, chatOwner, id, ThreadPatch{Research: &on}); err != nil {
		t.Fatal(err)
	}
	if m, err := w.ask(t, id, "look it up"); err != nil || m.State != model.TurnCompleted {
		t.Fatalf("research: %+v, %v", m, err)
	}
	for i, effort := range []string{"low", "max"} {
		args := read("args", n+i)
		if !strings.Contains(args, "--model\nclaude-opus-5-6\n--effort\n"+effort+"\n") || strings.Contains(args, "WebSearch") != (i == 0) {
			t.Errorf("step %d did not run on effort %s", i, effort)
		}
	}

	// A sandbox that fails repeats no credential either.
	if err := os.WriteFile(filepath.Join(jail, "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := w.o.UpdateThread(ctx, chatOwner, id, ThreadPatch{Research: &off}); err != nil {
		t.Fatal(err)
	}
	if m, err := w.ask(t, id, "broken"); err != nil || m.Failure != "isolation_unavailable" {
		t.Fatalf("broken: %+v, %v", m, err)
	}
	if !strings.Contains(logs.String(), "refused with Claude") {
		t.Errorf("the log misses the reason:\n%s", logs)
	}
	v, err := w.o.GetThread(ctx, chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	events, err := w.st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	timeline, _ := json.Marshal(events)
	if !strings.Contains(string(raw), "signed in with") {
		t.Error("the fake replies are not in the thread")
	}
	for _, s := range secrets {
		if strings.Contains(string(raw), s) || strings.Contains(logs.String(), s) || strings.Contains(string(timeline), s) {
			t.Errorf("a credential is in the thread, the log or the timeline")
		}
	}
}

// An expired sign-in and a full plan fail on the account that was chosen,
// with the words' ingredients, and no other account steps in.
func TestChatChosenAccountCannotRun(t *testing.T) {
	w := newChoiceWorld(t)
	jail := fakeClaudeJail(t, w.o)
	signInFolder(t, defaultFolder(t), "sk-ant-oat01-folder-default", time.Now().Add(time.Hour))
	id := testThread(t, w.o)
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus,newest", ""))
	signInFolder(t, w.work.ConfigDir, "sk-ant-oat01-folder-work", time.Now().Add(-time.Minute))
	m, err := w.ask(t, id, "expired")
	if err != nil || m.Failure != "credentials_unavailable" || ranOn(m.Run) != "Work/claude-opus-5-6/" {
		t.Fatalf("expired: %+v on %s, %v", m, ranOn(m.Run), err)
	}
	signInFolder(t, w.work.ConfigDir, "sk-ant-oat01-folder-work", time.Now().Add(time.Hour))
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	usage := &fakeUsage{}
	usage.set(claudeUsage(DefaultClaudeAccountID), claudeUsage(w.work.ID, fullWindow(resets)))
	w.o.SetUsageSource(usage)
	expireUsageCache(w.o)
	m, err = w.ask(t, id, "full")
	if err != nil || m.Failure != "usage_exhausted" || ranOn(m.Run) != "Work/claude-opus-5-6/" ||
		m.Run.ResetsAt == nil || !m.Run.ResetsAt.Equal(resets) {
		t.Fatalf("full: %+v on %+v, %v", m, m.Run, err)
	}
	if left, _ := filepath.Glob(filepath.Join(jail, "args.*")); len(left) != 0 {
		t.Fatalf("Claude Code was started %d times", len(left))
	}
	// Another account is the person's to pick, and then has its own limit.
	w.choose(t, id, claudeChoice(DefaultClaudeAccountID, "claude-opus,newest", ""))
	if m, err = w.ask(t, id, "full"); err != nil || m.State != model.TurnCompleted || m.Run.ResetsAt != nil || ranOn(m.Run) != "Default/claude-opus-5-6/" {
		t.Fatalf("switched: %+v on %s, %v", m, ranOn(m.Run), err)
	}
}

// A full weekly limit of one line of models stops only chats on that line,
// and the list says so for each model.
func TestChatBesideAFullModelLine(t *testing.T) {
	w := newChoiceWorld(t)
	ctx := t.Context()
	fakeClaudeJail(t, w.o)
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	usage := &fakeUsage{}
	w.o.SetUsageSource(usage)
	id := testThread(t, w.o)
	for _, tc := range []struct {
		full string
		// stopped are the models a turn on Work has no room for; "" is none chosen.
		stopped []string
	}{
		{"weekly-opus", []string{"", "claude-opus,newest", "claude-opus-5-6"}},
		{"weekly", []string{"", "claude-opus,newest", "claude-opus-5-6", "claude-sonnet,newest", "claude-sonnet-5-6"}},
		{"none", nil},
	} {
		usage.set(claudeUsage(DefaultClaudeAccountID), claudeLimits(w.work.ID, tc.full, resets))
		expireUsageCache(w.o)
		got, err := w.o.ChatChoices(ctx, chatOwner, "", id)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(got.Accounts, func(a ChatAccount) bool { return a.Account == w.work.ID })
		listed := map[string]ChatRoom{"": got.Accounts[i].ChatRoom}
		for _, f := range got.Accounts[i].Families {
			listed[f.Choice] = f.ChatRoom
		}
		for _, m := range got.Accounts[i].Models {
			listed[m.ID] = m.ChatRoom
		}
		for _, mdl := range []string{"", "claude-opus,newest", "claude-opus-5-6", "claude-sonnet,newest", "claude-sonnet-5-6"} {
			stopped := slices.Contains(tc.stopped, mdl)
			room, ok := listed[mdl]
			if !ok || room.Full != stopped || stopped != (room.ResetsAt != nil && room.ResetsAt.Equal(resets)) {
				t.Errorf("%s full: %q is listed as %+v (%t), want full=%t", tc.full, mdl, room, ok, stopped)
			}
			w.choose(t, id, claudeChoice(w.work.ID, mdl, ""))
			m, err := w.ask(t, id, "room?")
			if err != nil || (m.Failure == "usage_exhausted") != stopped || (m.State == model.TurnCompleted) == stopped || m.Run.AccountLabel != "Work" {
				t.Errorf("%s full: a turn on %q ended %s %q on %s, %v; want stopped=%t", tc.full, mdl, m.State, m.Failure, ranOn(m.Run), err, stopped)
			}
		}
	}
}

func defaultFolder(t *testing.T) string {
	t.Helper()
	dir := defaultClaudeConfigDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// More effort gets more time, and only that.
func TestChatRunTimeout(t *testing.T) {
	for effort, want := range map[string]time.Duration{"": threadTurnTimeout, "low": threadTurnTimeout, "max": 4 * threadTurnTimeout} {
		if got := newChatRun(model.ClaudeAccount{}, "", effort).timeout(); got != want {
			t.Errorf("effort %q: %s, want %s", effort, got, want)
		}
	}
}

// A server with Claude off says so in the turn, whatever was chosen.
func TestChatChoiceWithClaudeOff(t *testing.T) {
	w := newChoiceWorld(t)
	id := testThread(t, w.o)
	w.choose(t, id, claudeChoice(w.work.ID, "claude-opus-5-6", ""))
	w.o.turns.run = w.o.runClaudeTurn
	setConfig(w.o, func(c *config.Config) { c.Agents.Allowed = nil })
	if m, err := w.ask(t, id, "off"); err != nil || m.Failure != "provider_disabled" {
		t.Fatalf("%+v, %v", m, err)
	}
	if got, err := w.o.ChatChoices(t.Context(), chatOwner, "", id); err != nil || len(got.Accounts) != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
}

// The default of a shared agent is its owner's offer. Whoever else uses the
// agent runs it with their own access and blocks, is asked to pick where
// those refuse it, and keeps what they pick to themselves.
func TestSharedAgentDefaultIsAnOffer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	w := newShareWorld(t, model.AutonomyManage)
	ctx := t.Context()
	withoutCodex(w.o)
	noManagedSettings(t, w.o)
	w.o.modelCatalog = claudeCatalog(t, "opus 5.6", "sonnet 5.6")
	work, err := w.o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	def := claudeChoice(work.ID, "claude-opus,newest", "high")
	w.patch(t, ThreadAgentPatch{Choice: &def})
	bobs, cass := w.thread(t, w.bob), w.thread(t, w.cas)
	runs := func(person, thread, want string) {
		t.Helper()
		pick := w.o.chatRunFor(ctx, person, thread)
		got := choiceCode(pick.err)
		if pick.err == nil {
			got = ranOn(pick.run.record())
		}
		if got != want {
			t.Fatalf("runs on %s (%v), want %s", got, pick.err, want)
		}
	}
	const offer = "Work/claude-opus-5-6/high"
	runs(w.bob, bobs, offer)
	runs(w.cas, cass, offer)
	m, err := w.o.StartThreadTurn(WithSourceReader(ctx, w.as(t, w.cas)), w.cas, cass, "one", "question", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := settledTurns(t, w.o, w.cas, cass).Messages; ranOn(got[m.Seq-1].Run) != offer {
		t.Fatalf("Cas's turn ran on %s", ranOn(got[m.Seq-1].Run))
	}

	// Each person's own blocks decide, for them alone.
	opus := model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}}
	setPreferences(t, w.o, w.bob, model.PreferenceEverywhere, "", opus)
	runs(w.bob, bobs, model.AgentSkipModelBlocked)
	runs(w.cas, cass, offer)
	setPreferences(t, w.o, w.bob, model.PreferenceEverywhere, "", model.ModelPreferences{})
	setPreferences(t, w.o, w.cas, model.PreferenceEverywhere, "", opus)
	runs(w.bob, bobs, offer)
	runs(w.cas, cass, model.AgentSkipModelBlocked)
	if _, err := w.o.StartThreadTurn(WithSourceReader(ctx, w.as(t, w.cas)), w.cas, cass, "two", "question", 0); choiceCode(err) != model.AgentSkipModelBlocked {
		t.Fatalf("the turn: %v", err)
	}
	s := addSchedule(t, w.o, w.cas, cass, weeklyInput())
	dueAt(t, w.o, w.cas, s, time.Now().Add(-time.Second))
	w.o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, w.o, w.cas, s); got.LastRun.Failure != model.AgentSkipModelBlocked {
		t.Fatalf("the schedule: %+v", got.LastRun)
	}

	// Cas picks for this thread. The agent, and what Bob sees, stay.
	own := claudeChoice("", "claude-sonnet,newest", "")
	if _, err := w.o.UpdateThread(ctx, w.cas, cass, ThreadPatch{Choice: &own}); err != nil {
		t.Fatal(err)
	}
	runs(w.cas, cass, "Default/claude-sonnet-5-6/")
	runs(w.bob, bobs, offer)
	if _, err := w.o.UpdateThreadAgent(ctx, w.cas, w.agent.ID, ThreadAgentPatch{Choice: &own}, w.as(t, w.cas)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Cas changed the agent: %v", err)
	}
	if a := w.seen(t, w.bob); a == nil || a.Chat != def || a.Threads != 1 {
		t.Fatalf("Bob's agent became %+v", a)
	}
	setPreferences(t, w.o, w.cas, model.PreferenceEverywhere, "", model.ModelPreferences{})

	// An account no project of Cas's allows.
	policy := func(accounts ...string) {
		t.Helper()
		for _, p := range []*model.Project{w.atlas, w.pulse} {
			_, revision, err := w.o.st.ProjectCostPolicy(ctx, p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.o.SetProjectCostPolicy(ctx, p.ID, revision, model.ProjectCostPolicy{AllowedClaudeAccounts: accounts}); err != nil {
				t.Fatal(err)
			}
		}
	}
	fresh := w.thread(t, w.cas)
	policy(DefaultClaudeAccountID)
	runs(w.cas, fresh, model.AgentSkipAccountNotAllowed)
	runs(w.bob, bobs, offer)
	choices, err := w.o.ChatChoices(ctx, w.cas, w.agent.ID, fresh)
	if err != nil || choices.Default.Problem == nil || choices.Automatic.Run == nil || len(choices.Accounts) != 1 {
		t.Fatalf("Cas can pick from %+v, %v", choices, err)
	}
	policy()

	// Somebody else's default never spends Cas's money per turn unasked.
	if _, err := w.o.SetAgentBilling(ctx, AgentBillingInput{Kind: "claude", Account: work.ID, Billing: model.BillingAPIKey}); err != nil {
		t.Fatal(err)
	}
	runs(w.bob, bobs, offer)
	runs(w.cas, fresh, model.AgentSkipAccountPerTurn)
	if _, err := w.o.UpdateThread(ctx, w.cas, fresh, ThreadPatch{Choice: &def}); err != nil {
		t.Fatal(err)
	}
	runs(w.cas, fresh, offer)

	// Without the agent there is nothing to run or choose, own choice or not.
	w.share(t, false)
	if err := w.o.chatRunFor(ctx, w.cas, cass).err; !errors.Is(err, ErrAgentUnavailable) {
		t.Fatalf("without the agent: %v", err)
	}
	if _, err := w.o.UpdateThread(ctx, w.cas, cass, ThreadPatch{Choice: &own}); !errors.Is(err, ErrAgentUnavailable) {
		t.Fatalf("choose without the agent: %v", err)
	}
	if _, err := w.o.ChatChoices(ctx, w.cas, w.agent.ID, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("list without the agent: %v", err)
	}
	runs(w.bob, bobs, offer)
}
