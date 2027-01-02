package prompt

import (
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestParseFolderTrustAgyFixtures(t *testing.T) {
	for _, name := range []string{"agy_trust", "agy_trust_moved", "agy_trust_narrow"} {
		d := Parse("agy", fixture(t, name))
		ft := ParseFolderTrust("agy", d)
		if ft == nil {
			t.Fatalf("%s: ParseFolderTrust returned nil (dialog = %+v)", name, d)
		}
		if ft.Path != "/tmp/demo-project" || ft.Allow != 0 {
			t.Fatalf("%s: got %+v, want path /tmp/demo-project and allow 0", name, ft)
		}
	}
}

func TestParseFolderTrustInTheSandbox(t *testing.T) {
	for _, want := range []struct {
		agent, fixture string
		trust          FolderTrust
	}{
		{"claude", "claude_trust", FolderTrust{Path: "/home/dev/sandbox", Allow: 1}},
		{"claude", "claude_358_trust", FolderTrust{Path: "/tmp/platform-smoke-Ab12Cd/data/worktrees/tsk_abcdefghijklmnop", Allow: 1}},
		{"codex", "codex_trust", FolderTrust{Path: "/home/dev/sandbox4", Allow: 0}},
	} {
		d := Parse(want.agent, fixture(t, want.fixture))
		if got := ParseFolderTrust(want.agent, d); got == nil || *got != want.trust {
			t.Errorf("%s: %+v, want %+v (dialog %+v)", want.fixture, got, want.trust, d)
		}
	}
}

func TestParseFolderTrustRejects(t *testing.T) {
	valid := Parse("agy", fixture(t, "agy_trust"))
	if valid == nil {
		t.Fatal("fixture agy_trust did not parse")
	}
	clone := func(fn func(*model.Dialog)) *model.Dialog {
		d := *valid
		d.Options = append([]model.DialogOption(nil), valid.Options...)
		fn(&d)
		return &d
	}

	cases := []struct {
		name  string
		agent string
		d     *model.Dialog
	}{
		{"nil dialog", "agy", nil},
		{"codex trust of the whole repository", "codex", Parse("codex", fixture(t, "codex_179_trust"))},
		{"codex trust for another agent", "claude", Parse("codex", fixture(t, "codex_trust"))},
		{"agy question", "agy", Parse("agy", fixture(t, "agy_question_single"))},
		{"wrong title", "agy", clone(func(d *model.Dialog) { d.Title = "Other" })},
		{"wrong question", "agy", clone(func(d *model.Dialog) { d.Question = "Trust?" })},
		{"wrong body", "agy", clone(func(d *model.Dialog) { d.Context = "/tmp/demo-project\n\nSomething else." })},
		{"relative path", "agy", clone(func(d *model.Dialog) {
			d.Context = "demo-project\n\nAntigravity CLI requires permission to read, edit, and execute files here."
		})},
		{"truncated path", "agy", clone(func(d *model.Dialog) {
			d.Context = "/tmp/demo-…\n\nAntigravity CLI requires permission to read, edit, and execute files here."
		})},
		{"extra option", "agy", clone(func(d *model.Dialog) {
			d.Options = append(d.Options, model.DialogOption{Index: 2, Label: "Maybe"})
		})},
		{"multi select", "agy", clone(func(d *model.Dialog) { d.Multi = true })},
		{"buttons layout", "agy", clone(func(d *model.Dialog) { d.Layout = LayoutButtons })},
		{"swapped label", "agy", clone(func(d *model.Dialog) { d.Options[0].Label = "Yes, always" })},
	}
	for _, tc := range cases {
		if got := ParseFolderTrust(tc.agent, tc.d); got != nil {
			t.Errorf("%s: ParseFolderTrust = %+v, want nil", tc.name, got)
		}
	}
}
