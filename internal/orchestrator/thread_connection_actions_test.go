package orchestrator

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func askedConnection(t *testing.T, a model.AgentAction) (out connectionAsked) {
	t.Helper()
	if err := json.Unmarshal(a.Input, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The card shows the exact command and who gets it, and what the person accepts
// is what is stored.
func TestConnectionCard(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	card := cardFor(t, o, chatOwner, thread, stdioCall(map[string]any{"scope": "projects", "projects": []string{p.ID}, "auto_approve_tools": true}))
	asked := askedConnection(t, card)
	if to := asked.To; to.Command != "npx" || !slices.Equal(to.Args, []string{"-y", "tracker-mcp"}) || !to.AutoApproveTools || !to.Enabled ||
		to.Scope != "projects" || len(to.Projects) != 1 || to.Projects[0].Name != "Atlas" || asked.From != nil || !slices.Equal(card.Typed, []string{"TRACKER_TOKEN"}) {
		t.Fatalf("card %s", card.Input)
	}
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{"TRACKER_TOKEN": "tracker-value-1"}), true); err != nil {
		t.Fatal(err)
	}
	conns, err := o.loadConnections(t.Context())
	if err != nil || len(conns) != 1 {
		t.Fatalf("%v, %v", conns, err)
	}
	c := conns[0]
	if c.Command != "npx" || !slices.Equal(c.Args, []string{"-y", "tracker-mcp"}) || c.Env["TRACKER_TOKEN"] != "tracker-value-1" || !slices.Equal(c.Projects, []string{p.ID}) {
		t.Fatalf("stored %+v", c)
	}

	// Another command with the stored value: the card says so.
	card = cardFor(t, o, chatOwner, thread, connectionCall(map[string]any{"connection_id": c.ID, "command": "uvx", "args": []string{"tracker"}}))
	asked = askedConnection(t, card)
	if !asked.Redirected || !slices.Equal(asked.Kept, []string{"TRACKER_TOKEN"}) || asked.From.Command != "npx" || asked.To.Command != "uvx" || len(card.Typed) != 0 {
		t.Fatalf("card %s", card.Input)
	}
	if strings.Contains(string(card.Input), "tracker-value-1") {
		t.Fatal("the card shows a stored value")
	}
	time.Sleep(3 * time.Millisecond)
	if _, err := o.UpdateConnection(t.Context(), c.ID, ConnectionInput{Description: sp("Edited by a person")}); err != nil {
		t.Fatal(err)
	}
	if _, err := accept(t, o, chatOwner, thread, card.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed since: %v", err)
	}
	if now, _ := o.GetConnection(t.Context(), c.ID); now.Command != "npx" {
		t.Fatalf("stored %+v", now)
	}

	// Adding and removing a value keeps the other.
	card = cardFor(t, o, chatOwner, thread, connectionCall(map[string]any{"connection_id": c.ID, "values": []string{"REGION"}}))
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{"REGION": "eu"}), true); err != nil {
		t.Fatal(err)
	}
	card = cardFor(t, o, chatOwner, thread, connectionCall(map[string]any{"connection_id": c.ID, "remove_values": []string{"TRACKER_TOKEN"}}))
	if _, err := accept(t, o, chatOwner, thread, card.ID); err != nil {
		t.Fatal(err)
	}
	if now, _ := o.GetConnection(t.Context(), c.ID); len(now.Env) != 1 || now.Env["REGION"] != "eu" {
		t.Fatalf("values %v", now.EnvKeys)
	}
}

// What a person once put in the arguments is masked on the card, and a change
// of something else does not write the mask back.
func TestConnectionCardMasks(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	args := []string{"--api-key", "argument-private-1", "--token=private-2", "--header", "Authorization: Bearer private-3", "serve"}
	c, err := o.CreateConnection(t.Context(), ConnectionInput{Name: sp("old"), Kind: sp("mcp"), Transport: sp("stdio"), Command: sp("tool"), Args: &args})
	if err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	card := cardFor(t, o, chatOwner, thread, connectionCall(map[string]any{"connection_id": c.ID, "description": "The old tool"}))
	if strings.Contains(string(card.Input), "private-") {
		t.Fatalf("card %s", card.Input)
	}
	if shown := askedConnection(t, card).To.Args; len(shown) != 6 || shown[2] != "--token=[token]" || shown[4] != "Authorization: Bearer [token]" || shown[5] != "serve" {
		t.Fatalf("args %q", shown)
	}
	if _, err := accept(t, o, chatOwner, thread, card.ID); err != nil {
		t.Fatal(err)
	}
	if now, _ := o.GetConnection(t.Context(), c.ID); now.Description != "The old tool" || !slices.Equal(now.Args, args) {
		t.Fatalf("stored %+v", now)
	}
}

// Another transport loses the values that belonged to the old one: the card says
// which, and accepting does just that.
func TestConnectionCardTransport(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	card := cardFor(t, o, chatOwner, thread, stdioCall(nil))
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{"TRACKER_TOKEN": "tracker-value-1"}), true); err != nil {
		t.Fatal(err)
	}
	conns, err := o.loadConnections(t.Context())
	if err != nil || len(conns) != 1 {
		t.Fatalf("%v, %v", conns, err)
	}
	card = cardFor(t, o, chatOwner, thread, connectionCall(map[string]any{"connection_id": conns[0].ID, "transport": "http",
		"url": "https://mcp.example/", "values": []string{"X-Key"}}))
	if asked := askedConnection(t, card); !slices.Equal(asked.Removed, []string{"TRACKER_TOKEN"}) || !slices.Equal(card.Typed, []string{"X-Key"}) || len(asked.Kept) != 0 {
		t.Fatalf("card %s", card.Input)
	}
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{"X-Key": "header-value-1"}), true); err != nil {
		t.Fatal(err)
	}
	now, err := o.GetConnection(t.Context(), conns[0].ID)
	if err != nil || now.URL != "https://mcp.example/" || now.Command != "" || len(now.Env) != 0 || now.Headers["X-Key"] != "header-value-1" {
		t.Fatalf("stored %+v, %v", now, err)
	}
}

func TestConnectionRefusals(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	other := createTestProject(t, o, "Borealis", t.TempDir())
	if _, err := o.CreateSecret(t.Context(), other.ID, SecretInput{Name: sp("THEIRS"), Value: sp("borealis-private-value")}); err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	card := cardFor(t, o, chatOwner, thread, stdioCall(nil))
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{"TRACKER_TOKEN": "tracker-value-1"}), true); err != nil {
		t.Fatal(err)
	}
	fresh := func(more map[string]any) toolCall {
		c := stdioCall(map[string]any{"name": "fresh"})
		for k, v := range more {
			c.input[k] = v
		}
		return c
	}
	remote := func(url string) toolCall {
		return connectionCall(map[string]any{"name": "fresh", "kind": "mcp", "transport": "http", "url": url})
	}
	for _, c := range []struct {
		call toolCall
		want string
	}{
		{stdioCall(nil), "tracker"},
		{fresh(map[string]any{"env": map[string]string{"A": "b"}}), ""},
		{fresh(map[string]any{"values": []string{"TOKEN=abc"}}), "names only"},
		{fresh(map[string]any{"args": []string{"--token", "abc"}}), "--token"},
		{fresh(map[string]any{"args": []string{"tracker-value-1"}}), "holds a secret value"},
		{fresh(map[string]any{"args": []string{"borealis-private-value"}}), "holds a secret value"},
		{fresh(map[string]any{"command": "sh -c borealis-private-value"}), "holds a secret value"},
		{fresh(map[string]any{"projects": []string{other.ID}, "scope": "projects"}), ""},
		{remote("https://me:pass@mcp.example"), ""},
		{fresh(map[string]any{"args": []string{"--token=abc"}}), "args"},
		{fresh(map[string]any{"args": []string{"API_KEY=abc", "tracker"}}), "args"},
		{fresh(map[string]any{"args": []string{"--header", "Authorization: Bearer abc"}}), "args"},
		{fresh(map[string]any{"command": "env API_KEY=abc tracker"}), "command"},
		{remote("https://mcp.example/?api_key=abc"), "url"},
		{remote("not a url"), ""},
		{connectionCall(map[string]any{"connection_id": "con_none", "enabled": false}), ""},
	} {
		refusedCall(t, o, thread, c.call, c.want)
	}
}

// Naming a variable is how a credential belongs in a command.
func TestInlineCredential(t *testing.T) {
	for _, text := range []string{"Authorization: Bearer ${TRACKER_TOKEN}", "--token=$TRACKER_TOKEN", "--token-file", "--max-tokens=500",
		"npx -y token-tracker", "https://mcp.example/token/list?page=2", "--token --verbose"} {
		if inlineCredentialRE.MatchString(text) {
			t.Errorf("%q is not a credential", text)
		}
	}
	for _, text := range []string{"X-Api-Key: abc", "https://mcp.example/?a=1&access_key=abc", "tool --password abc", `API_KEY="abc"`} {
		if !inlineCredentialRE.MatchString(text) {
			t.Errorf("%q is a credential", text)
		}
	}
}
