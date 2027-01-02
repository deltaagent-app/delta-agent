package taskhome

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// agentRecipe gives a run the home of its agent.
func agentRecipe() *model.SandboxRecipe {
	return &model.SandboxRecipe{Mounts: []model.SandboxMount{{Part: model.SandboxHome, Access: model.SandboxWrite, Shared: model.SandboxSharedAgent}}}
}

// The tasks of one agent share one home and no other agent has it. A kind
// that is not a plain name gets none.
func TestPrepareAnAgentsHome(t *testing.T) {
	homes := map[string]string{}
	req := request(t, "", agentRecipe())
	for _, agent := range []string{"opencode", "aider", "my_own-2"} {
		req.Agent = agent
		for _, id := range []string{"tsk_a", "tsk_b"} {
			req.TaskID = id
			h := prepare(t, req)
			if len(h.Mounts) != 1 || h.Mounts[0].Source != h.Dir || h.Mounts[0].ReadOnly || h.Dir != For(req.DataDir, id, agent, req.Recipe) {
				t.Errorf("%s: home %s, mounts %+v", agent, h.Dir, h.Mounts)
			}
			if other, ok := homes[h.Dir]; ok && other != agent {
				t.Errorf("%s has the home of %s", agent, other)
			}
			homes[h.Dir] = agent
		}
		if info, err := os.Stat(filepath.Dir(AgentDir(req.DataDir, agent))); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", agent, info, err)
		}
	}
	if len(homes) != 3 {
		t.Errorf("homes = %v", homes)
	}
	for _, agent := range []string{"", ".", "..", "../claude", "a/b", "Claude", "a\x00"} {
		req.Agent = agent
		if _, err := Prepare(req); err == nil || AgentDir(req.DataDir, agent) != "" {
			t.Errorf("kind %q got a home", agent)
		}
	}
	req.Agent, req.Recipe.Mounts[0].Shared = "opencode", model.SandboxSharedTasks
	if _, err := Prepare(req); err == nil {
		t.Error("a recipe with the home every container shares was prepared")
	}
}

// Claude Code starts in its home only with a sign-in there, and a link an
// agent planted is not one.
func TestClaudeNeedsASignInInItsHome(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "credentials")
	write(t, outside, "{}")
	for name, tc := range map[string]struct {
		file, body string
		link       bool
		want       bool
	}{
		"nothing":            {},
		"its own":            {file: ".credentials.json", body: "{}", want: true},
		"an empty file":      {file: ".credentials.json"},
		"a key helper":       {file: "settings.json", body: `{"apiKeyHelper":"/bin/key"}`, want: true},
		"a provider":         {file: "settings.json", body: `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`, want: true},
		"other settings":     {file: "settings.json", body: `{"env":{"EDITOR":"vi","ANTHROPIC_API_KEY":""}}`},
		"settings not JSON":  {file: "settings.json", body: `{`},
		"settings by a link": {file: "settings.json", link: true},
	} {
		t.Run(name, func(t *testing.T) {
			req := request(t, "claude", agentRecipe())
			path := filepath.Join(AgentDir(req.DataDir, "claude"), ".claude", tc.file)
			switch {
			case tc.link:
				write(t, outside, `{"apiKeyHelper":"/bin/key"}`)
				symlink(t, outside, path)
			case tc.file != "":
				write(t, path, tc.body)
			}
			_, err := Prepare(req)
			var missing *NoSignInError
			if tc.want && err != nil || !tc.want && !errors.As(err, &missing) {
				t.Fatalf("Prepare = %v, want signed in %v", err, tc.want)
			}
			if missing != nil && (!strings.Contains(err.Error(), "container login claude --sandbox") || !strings.Contains(err.Error(), "Settings")) {
				t.Errorf("the reason does not say what to do: %v", err)
			}
		})
	}
}

// An added Claude account starts only on the sign-in in its own folder of the
// home: on another one its tasks would run on somebody else's account.
func TestAnAddedClaudeAccountNeedsItsOwnSignIn(t *testing.T) {
	const account = "cacct_work"
	req := request(t, "claude", agentRecipe())
	home := AgentDir(req.DataDir, "claude")
	write(t, filepath.Join(home, ".claude", ".credentials.json"), "{}")
	prepare(t, req)
	req.Account = "default"
	prepare(t, req)

	refused := func(when string) {
		t.Helper()
		_, err := Prepare(req)
		var missing *NoSignInError
		if !errors.As(err, &missing) || missing.Command() != "delta-agent container login claude --sandbox --account "+account ||
			!strings.Contains(err.Error(), missing.Command()) {
			t.Fatalf("%s: Prepare = %v", when, err)
		}
	}
	req.Account = account
	refused("only the default account is signed in")
	dir, err := MakeClaudeAccount(home, account)
	if err != nil {
		t.Fatal(err)
	}
	refused("its folder holds no sign-in")
	write(t, filepath.Join(dir, ".credentials.json"), "{}")
	prepare(t, req)

	// Its conversations are with the other ones, and making it again keeps it.
	write(t, filepath.Join(home, ".claude", "projects", "-work", "s.jsonl"), "said")
	if _, err := MakeClaudeAccount(home, account); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "projects", "-work", "s.jsonl")); err != nil || string(raw) != "said" {
		t.Errorf("the conversations = %q, %v", raw, err)
	}
	prepare(t, req)
}

// A folder that a task planted as a link out of the home is not followed.
func TestMakeClaudeAccountStaysInTheHome(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	symlink(t, outside, filepath.Join(home, ClaudeAccountsName))
	if _, err := MakeClaudeAccount(home, "cacct_work"); err == nil {
		t.Error("a link out of the home was followed")
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Errorf("made outside the home: %v", left)
	}
	for _, account := range []string{"", "default", "..", "a/b"} {
		if dir, err := MakeClaudeAccount(t.TempDir(), account); err == nil {
			t.Errorf("account %q got %s", account, dir)
		}
	}
}
