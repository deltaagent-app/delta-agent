package transcript

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryClaudeWithLogUsesNative(t *testing.T) {
	home := t.TempDir()
	repo := "/home/user/dev/demo"
	session := "native-session"
	logPath := filepath.Join(home, ".claude", "projects", "-home-user-dev-demo", session+".jsonl")
	copyFixture(t, logPath, "session.jsonl", 0o644)

	reg := NewRegistry(Deps{HomeDir: home})
	src, err := reg.For(RunRef{AgentKind: AgentClaude, AgentSessionID: session, RepoPath: repo, PaneID: "pane-1"})
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	if _, ok := src.(*claudeSource); !ok {
		t.Fatalf("source = %T, want *claudeSource", src)
	}

	msgs, _, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(msgs) != 11 {
		t.Fatalf("Read got %d messages, want 11", len(msgs))
	}
}

func TestRegistryNativeForEveryKind(t *testing.T) {
	home := t.TempDir()
	repo := "/home/user/dev/demo"

	claudeSession := "native-claude"
	copyFixture(t,
		filepath.Join(home, ".claude", "projects", "-home-user-dev-demo", claudeSession+".jsonl"),
		"session.jsonl", 0o644)
	installCodexFixture(t, home, codexFixtureSession)
	installOpenCodeFixture(t, home, openCodeFixtureSession)
	agySession := "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	writeAgyTranscript(t, home, agySession, "transcript_full.jsonl", agyFixtureBody)

	reg := NewRegistry(Deps{HomeDir: home})

	cases := []struct {
		kind    string
		session string
		check   func(Source) bool
	}{
		{AgentClaude, claudeSession, func(s Source) bool { _, ok := s.(*claudeSource); return ok }},
		{AgentCodex, codexFixtureSession, func(s Source) bool { _, ok := s.(*codexSource); return ok }},
		{AgentOpenCode, openCodeFixtureSession, func(s Source) bool { _, ok := s.(*opencodeSource); return ok }},
		{AgentAgy, agySession, func(s Source) bool { _, ok := s.(*agySource); return ok }},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			src, err := reg.For(RunRef{
				AgentKind:      tc.kind,
				AgentSessionID: tc.session,
				RepoPath:       repo,
				PaneID:         "pane-1",
			})
			if err != nil {
				t.Fatalf("For: %v", err)
			}
			t.Cleanup(func() { _ = src.Close() })
			if !tc.check(src) {
				t.Fatalf("source = %T, want a native source", src)
			}
		})
	}
}

// A missing native log is reported, never replaced by terminal output: the
// conversation shows only what the agent logged.
func TestRegistryWithoutNativeLogReportsNoTranscript(t *testing.T) {
	reg := NewRegistry(Deps{HomeDir: t.TempDir()})

	cases := []RunRef{
		{AgentKind: AgentClaude, AgentSessionID: "missing", RepoPath: "/repo", PaneID: "pane"},
		{AgentKind: AgentClaude, RepoPath: "/repo", PaneID: "pane"}, // session id not known yet
		{AgentKind: AgentCodex, AgentSessionID: "missing", PaneID: "pane"},
		{AgentKind: AgentOpenCode, AgentSessionID: "ses_missing", PaneID: "pane"},
		{AgentKind: AgentAgy, AgentSessionID: "missing", PaneID: "pane"},
		{AgentKind: AgentAgy, RepoPath: "/repo", PaneID: "pane"}, // session id not known yet
	}
	for _, ref := range cases {
		if src, err := reg.For(ref); !errors.Is(err, ErrNoTranscript) || src != nil {
			t.Fatalf("%s %q For = (%v, %v), want nil and ErrNoTranscript", ref.AgentKind, ref.AgentSessionID, src, err)
		}
	}
}

func TestRegistryNativeAndCapabilities(t *testing.T) {
	reg := NewRegistry(Deps{})

	for _, kind := range []string{AgentClaude, AgentCodex, AgentOpenCode, AgentAgy} {
		if !reg.Native(kind) {
			t.Errorf("Native(%q) = false, want true", kind)
		}
		caps := reg.Capabilities(kind)
		set := make(map[string]bool, len(caps))
		for _, cap := range caps {
			set[cap] = true
		}
		for _, want := range []string{"structured_tools", "thinking", "usage"} {
			if !set[want] {
				t.Errorf("Capabilities(%q) = %v, missing %q", kind, caps, want)
			}
		}
		if set["resume"] {
			t.Errorf("Capabilities(%q) owns resume; the orchestrator must add it", kind)
		}
	}

	if reg.Native("aider") {
		t.Error("Native(aider) = true, want false")
	}
	if caps := reg.Capabilities("aider"); caps != nil {
		t.Errorf("Capabilities(aider) = %v, want nil", caps)
	}
}

func TestRegistryAvailable(t *testing.T) {
	reg := NewRegistry(Deps{})
	cases := map[string]bool{
		AgentClaude:   true,
		AgentCodex:    true,
		AgentOpenCode: true,
		AgentAgy:      true,
		"aider":       false,
		"":            false,
	}
	for kind, want := range cases {
		if got := reg.Available(kind); got != want {
			t.Errorf("Available(%q) = %v, want %v", kind, got, want)
		}
	}
}

func TestRegistryUnknownKind(t *testing.T) {
	reg := NewRegistry(Deps{})
	src, err := reg.For(RunRef{AgentKind: "aider", PaneID: "pane"})
	if src != nil {
		t.Fatalf("source = %v, want nil", src)
	}
	if !errors.Is(err, ErrUnsupportedAgent) {
		t.Fatalf("error = %v, want ErrUnsupportedAgent", err)
	}
}

func TestRegistryNil(t *testing.T) {
	var reg *Registry
	if _, err := reg.For(RunRef{AgentKind: AgentCodex}); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("error = %v, want ErrNoTranscript", err)
	}
	if got := reg.HomeDir(); got != "" {
		t.Fatalf("nil Registry.HomeDir() = %q, want empty", got)
	}
}

// TestRegistryOpenCodeHonoursXDGDataHome checks that a registry reading the
// process's own home honours XDG_DATA_HOME for OpenCode, while an explicit
// HomeDir (agent user view, container home, test home) ignores it.
func TestRegistryOpenCodeHonoursXDGDataHome(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", xdg)

	installOpenCodeFixture(t, home, "ses_home")
	xdgDB := filepath.Join(xdg, "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(xdgDB), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", xdgDB)
	if err != nil {
		t.Fatal(err)
	}
	createOpenCodeSchema(t, db)
	mustExec(t, db, `INSERT INTO session (id, model) VALUES ('ses_xdg', '{"id":"gpt-test","providerID":"acme"}')`)
	mustExec(t, db, `INSERT INTO message VALUES ('m1', 'ses_xdg', 1000, '{"role":"assistant"}')`)
	mustExec(t, db, `INSERT INTO part VALUES ('p1', 'm1', 'ses_xdg', 1001, '{"type":"text","text":"from xdg"}')`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	own := NewRegistry(Deps{})
	if own.Home() != home {
		t.Fatalf("own.Home() = %q, want %q", own.Home(), home)
	}
	if own.HomeDir() != "" {
		t.Fatalf("own.HomeDir() = %q, want empty", own.HomeDir())
	}
	src, err := own.For(RunRef{AgentKind: AgentOpenCode, AgentSessionID: "ses_xdg"})
	if err != nil {
		t.Fatalf("own.For(ses_xdg): %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	if got := src.(*opencodeSource).path; got != xdgDB {
		t.Fatalf("own.For(ses_xdg) path = %q, want %q", got, xdgDB)
	}
	msgs, _, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("own.For(ses_xdg).Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "from xdg" {
		t.Fatalf("own.For(ses_xdg) messages = %+v, want reply from xdg", msgs)
	}

	explicit := NewRegistry(Deps{HomeDir: home})
	if explicit.HomeDir() != home {
		t.Fatalf("explicit.HomeDir() = %q, want %q", explicit.HomeDir(), home)
	}
	src, err = explicit.For(RunRef{AgentKind: AgentOpenCode, AgentSessionID: "ses_home"})
	if err != nil {
		t.Fatalf("explicit.For(ses_home): %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	wantHomeDB := openCodeDBPath(home)
	if got := src.(*opencodeSource).path; got != wantHomeDB {
		t.Fatalf("explicit.For(ses_home) path = %q, want %q", got, wantHomeDB)
	}
	msgs, _, err = src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("explicit.For(ses_home).Read: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatalf("explicit.For(ses_home) returned no messages")
	}
}
