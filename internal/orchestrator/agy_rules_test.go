package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestKeepAgyRules(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	keep := func(mode string) (string, error) {
		run := model.Run{AgentKind: "agy", PermissionMode: mode}
		args, err := o.keepAgyRules(context.Background(), o.localHost(), run, o.runPermissionLaunch(run).Args)
		return strings.Join(args, " "), err
	}
	expect := func(mode, want string) {
		t.Helper()
		if got, err := keep(mode); err != nil || got != want {
			t.Errorf("%s = %q, %v\nwant %q", mode, got, err, want)
		}
	}
	settings := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}

	// No settings file, or none of its rules in a list the mode sets.
	expect(model.PermissionAsk, "--settings "+agyAskSettings)
	writeFile(t, settings, `{"permissions":{"allow":["command(ls)"],"deny":["command(rm)"]}}`)
	expect(model.PermissionAsk, "--settings "+agyAskSettings)

	// The mode's list would replace the person's: both are passed. A byte
	// order mark is what Windows editors write.
	writeFile(t, settings, "\xef\xbb\xbf"+`{"permissions":{"allow":["command(*)"],"ask":["command(git push)","write_file(*)"],"deny":["read_file(.env)"]}}`)
	expect(model.PermissionAsk, `--settings {"agentMode":"","permissions":{"ask":["write_file(*)","command(git push)"]},"toolPermission":"request-review"}`)
	expect(model.PermissionReadOnly, `--mode plan --settings {"permissions":{"deny":["write_file(*)","command(*)","read_url(*)","execute_url(*)","mcp(*)","read_file(.env)"]},"toolPermission":"always-proceed"}`)
	// Modes that set no list leave the person's to the CLI.
	expect(model.PermissionEdit, "--mode accept-edits --settings "+agyEditSettings)
	expect(model.PermissionFull, "--dangerously-skip-permissions --settings "+agyFullSettings)
	expect(model.PermissionCLI, "")

	// Rules that cannot be read fail the start.
	writeFile(t, settings, `{"permissions":`)
	if got, err := keep(model.PermissionAsk); err == nil {
		t.Errorf("unreadable settings = %q, want an error", got)
	}
	expect(model.PermissionEdit, "--mode accept-edits --settings "+agyEditSettings)
}
