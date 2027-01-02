package orchestrator

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// rereadRig is a live Claude run whose log the real tailer reads, and reads
// again from its start for each restart.
type rereadRig struct {
	t       *testing.T
	o       *Orchestrator
	st      *store.Store
	home    string
	db      string
	log     string
	task    model.Task
	run     model.Run
	base    time.Time
	replies int
}

func newRereadRig(t *testing.T) *rereadRig {
	t.Helper()
	installFakeAgent(t, "claude")
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := &rereadRig{t: t, home: home, db: filepath.Join(t.TempDir(), "reread.db"), base: time.Now().UTC().Add(-time.Minute)}
	writeTestStoreTemplate(t, r.db)
	r.open()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	project := createTestProject(t, r.o, "Reread", repo)
	r.log = filepath.Join(home, ".claude", "projects", strings.ReplaceAll(repo, "/", "-"), "sess-reread.jsonl")
	writeClaudeLog(t, r.log)
	r.task = model.Task{
		ID: "tsk_reread", ProjectID: project.ID, Title: "reread", Prompt: "do it", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: r.base, UpdatedAt: r.base,
	}
	if err := r.st.CreateTask(context.Background(), r.task); err != nil {
		t.Fatal(err)
	}
	r.run = model.Run{
		ID: "run_reread", TaskID: r.task.ID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		AgentSessionID: "sess-reread", Status: model.RunRunning, StartedAt: r.base, LastActivityAt: r.base,
		PromptDeliveryID: "delivered",
	}
	if err := r.st.CreateRun(context.Background(), r.run); err != nil {
		t.Fatal(err)
	}
	r.attach()
	return r
}

// open starts an orchestrator on the rig's database.
func (r *rereadRig) open() {
	r.t.Helper()
	st, err := store.Open(r.db)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	stubScratchpadCleanup(o)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: r.home})
	o.timing.tailTick = 20 * time.Millisecond
	r.t.Cleanup(o.Close)
	r.o, r.st = o, st
}

func (r *rereadRig) attach() { r.o.attach(context.Background(), r.task, r.run, "pane_reread") }

// write appends a reply to the log, by default a second after the last one.
func (r *rereadRig) write(text string) {
	r.t.Helper()
	r.replies++
	r.writeAt(r.base.Add(time.Duration(r.replies)*time.Second), text)
}

func (r *rereadRig) writeAt(at time.Time, text string) {
	r.t.Helper()
	f, err := os.OpenFile(r.log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = f.WriteString(claudeTextLine(at, fmt.Sprintf("a%d", time.Now().UnixNano()), "assistant", text))
	_ = f.Close()
	if err != nil {
		r.t.Fatal(err)
	}
}

// settle writes a plain reply and waits until it is stored: everything before
// it in the log was handled then.
func (r *rereadRig) settle() {
	r.t.Helper()
	r.replies++
	r.settleAt(r.base.Add(time.Duration(r.replies) * time.Second))
}

func (r *rereadRig) settleAt(at time.Time) {
	r.t.Helper()
	marker := fmt.Sprintf("marker %d", time.Now().UnixNano())
	r.writeAt(at, marker)
	r.wait(marker)
}

// wait polls the conversation until a row contains want.
func (r *rereadRig) wait(want string) {
	r.t.Helper()
	deadline := time.Now().Add(testWaitBound(r.t))
	for {
		msgs, _, err := r.st.ListMessages(context.Background(), r.run.ID, 0, 0)
		if err != nil {
			r.t.Fatal(err)
		}
		if slices.ContainsFunc(msgs, func(m model.Message) bool { return strings.Contains(m.Content, want) }) {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("no message with %q in %+v", want, msgs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// reread attaches a new reader and waits until it passed the whole log. The
// marker is written after the attach, so only the new reader can store it.
func (r *rereadRig) reread() {
	r.t.Helper()
	r.attach()
	r.settle()
}

// artifacts lists the task's artifacts as "title vN body", sorted.
func (r *rereadRig) artifacts() []string {
	r.t.Helper()
	list, err := r.st.ListArtifacts(context.Background(), store.ArtifactFilter{TaskID: r.task.ID})
	if err != nil {
		r.t.Fatal(err)
	}
	out := []string{}
	for _, a := range list {
		full, err := r.st.GetArtifact(context.Background(), a.ID)
		if err != nil {
			r.t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s v%d %s", full.Title, full.Version, full.HTML))
	}
	slices.Sort(out)
	return out
}

func (r *rereadRig) want(when string, want ...string) {
	r.t.Helper()
	if got := r.artifacts(); !slices.Equal(got, want) {
		r.t.Fatalf("%s: artifacts = %q, want %q", when, got, want)
	}
}

// statuses counts the status lines that start with prefix.
func (r *rereadRig) statuses(prefix string) int {
	r.t.Helper()
	n := 0
	for _, line := range statusLines(r.t, r.o, r.task.ID) {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func artifactBlock(key, title, body string) string {
	head := "type: doc\ntitle: " + title
	if key != "" {
		head = "key: " + key + "\n" + head
	}
	return "````delta-agent:artifact\n" + head + "\n---\n" + body + "\n````"
}

// TestRereadAppliesAnArtifactBlockOnce: a restart, a reconcile and a runner's
// reconnect read a run's log from its start. No block is applied again.
func TestRereadAppliesAnArtifactBlockOnce(t *testing.T) {
	t.Run("a block without a key", func(t *testing.T) {
		r := newRereadRig(t)
		r.write("Done.\n\n" + artifactBlock("", "Notes", "<p>one</p>"))
		r.settle()
		r.want("first read", "Notes v1 <p>one</p>")
		r.reread()
		r.want("read again", "Notes v1 <p>one</p>")
		if n := r.statuses("Artifacts: "); n != 1 {
			t.Fatalf("%d artifact status lines, want 1", n)
		}
	})
	t.Run("two versions", func(t *testing.T) {
		r := newRereadRig(t)
		r.write("First.\n\n" + artifactBlock("plan", "Plan", "<p>one</p>"))
		r.write("Second.\n\n" + artifactBlock("plan", "Plan", "<p>two</p>"))
		r.settle()
		r.want("first read", "Plan v2 <p>two</p>")
		r.reread()
		r.want("read again", "Plan v2 <p>two</p>")
	})
	t.Run("a person's edit", func(t *testing.T) {
		r := newRereadRig(t)
		r.write("Done.\n\n" + artifactBlock("plan", "Plan", "<p>agent</p>"))
		r.settle()
		a, err := r.st.GetArtifactByKey(context.Background(), r.task.ID, "plan")
		if err != nil {
			t.Fatal(err)
		}
		edited := "<p>person</p>"
		if _, err := r.o.UpdateArtifact(context.Background(), a.ID, ArtifactInput{HTML: &edited}); err != nil {
			t.Fatal(err)
		}
		r.reread()
		r.want("read again", "Plan v2 <p>person</p>")
	})
	t.Run("replies that are only a block", func(t *testing.T) {
		r := newRereadRig(t)
		r.write(artifactBlock("", "Notes", "<p>one</p>"))
		r.write(artifactBlock("plan", "Plan", "<p>one</p>"))
		r.write(artifactBlock("plan", "Plan", "<p>two</p>"))
		r.settle()
		r.reread()
		r.want("read again", "Notes v1 <p>one</p>", "Plan v2 <p>two</p>")
	})
	t.Run("a block that failed", func(t *testing.T) {
		r := newRereadRig(t)
		r.write("Done.\n\n````delta-agent:artifact\ntype: doc\ntitle: Late\nfile: late.html\n````")
		r.write("````delta-agent:artifact\ntype: nonsense\n````")
		r.settle()
		before := r.statuses("Artifact block ignored") + r.statuses("An artifact block was ignored")
		if before != 2 {
			t.Fatalf("status lines = %q, want 2 about ignored blocks", statusLines(t, r.o, r.task.ID))
		}
		// The file exists by now: what it holds belongs to a later moment.
		writeTestFile(t, filepath.Join(r.task.RepoPath, "late.html"), "<p>late</p>")
		r.reread()
		r.want("read again")
		if n := r.statuses("Artifact block ignored") + r.statuses("An artifact block was ignored"); n != before {
			t.Fatalf("%d lines about ignored blocks after a re-read, want %d", n, before)
		}
	})
}

// Publishing an earlier text again in a later reply is a new version, and a
// re-read leaves it at that.
func TestRepublishedArtifactIsANewVersion(t *testing.T) {
	r := newRereadRig(t)
	for _, body := range []string{"<p>one</p>", "<p>two</p>", "<p>one</p>"} {
		r.write("Here.\n\n" + artifactBlock("plan", "Plan", body))
	}
	r.settle()
	r.want("first read", "Plan v3 <p>one</p>")
	r.reread()
	r.want("read again", "Plan v3 <p>one</p>")
}

// A server that stopped halfway a reply left the blocks after the last mark.
// The next reader applies those, and only those.
func TestRereadGoesOnAfterTheLastHandledBlock(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Partial", repo)
	createAgentTask(t, st, "tsk_part", project.ID, repo)
	reply := replyRef{runID: "run_tsk_part", sourceKey: "a1:0", at: time.Now().UTC()}
	text := artifactBlock("", "One", "<p>1</p>") + "\n\n" + artifactBlock("", "Two", "<p>2</p>") + "\n\n" + artifactBlock("", "Three", "<p>3</p>")
	from := store.ReplyBlock{RunID: reply.runID, SourceKey: reply.sourceKey, Module: modules.Artifacts}
	one := model.Artifact{ProjectID: project.ID, TaskID: "tsk_part", RunID: reply.runID, Type: "doc", Title: "One", HTML: "<p>1</p>", Version: 1, CreatedBy: model.ArtifactByAgent}
	if _, err := st.CreateArtifactFrom(ctx, one, &from); err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	o.captureArtifacts(stopped, "tsk_part", reply, text)
	for range 2 {
		o.captureArtifacts(ctx, "tsk_part", reply, text)
	}
	list, err := st.ListArtifacts(ctx, store.ArtifactFilter{TaskID: "tsk_part"})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, a := range list {
		titles = append(titles, a.Title)
	}
	slices.Sort(titles)
	if !slices.Equal(titles, []string{"One", "Three", "Two"}) {
		t.Fatalf("artifacts = %q, want one of each", titles)
	}
	if got := statusLines(t, o, "tsk_part"); len(got) != 2 {
		t.Fatalf("status lines = %q, want one for Two and one for Three", got)
	}
}

// A block handled while its module was on is not reported as refused when the
// log is read again with the module off, also when the reply was nothing else.
func TestRereadWithTheModuleOffRefusesNothingOld(t *testing.T) {
	r := newRereadRig(t)
	learning := "```delta-agent:learnings\n" + `{"memories":[{"content":"Run the race detector","category":"convention","importance":4}]}` + "\n```"
	issue := "````delta-agent:issue\ntitle: Follow-up\n---\nFound while testing.\n````"
	for _, block := range []string{artifactBlock("", "Notes", "<p>one</p>"), learning, issue} {
		r.write(block)
	}
	r.settle()
	r.want("first read", "Notes v1 <p>one</p>")
	setModules(t, r.o, r.task.ProjectID, allOff())
	r.reread()
	for _, prefix := range []string{"Artifact not published", "Learning not proposed", "Issue not filed"} {
		if n := r.statuses(prefix); n != 0 {
			t.Errorf("%d lines %q for a block that was handled", n, prefix)
		}
	}
	msgs, _, err := r.st.ListMessages(context.Background(), r.run.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "delta-agent:") {
			t.Errorf("a handled block came back as a message: %q", m.Content)
		}
	}
}

// TestUpgradeDoesNotApplyOldBlocksAgain upgrades a database of schema 137
// with a live run. The first start reads the run's log again without a mark
// for any of its replies.
func TestUpgradeDoesNotApplyOldBlocksAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle bool // a plain reply is the last thing the old build stored
	}{{"a reply after the blocks", true}, {"a block is the last reply", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRereadRig(t)
			r.write("First.\n\n" + artifactBlock("plan", "Plan", "<p>one</p>"))
			r.write("Second.\n\n" + artifactBlock("plan", "Plan", "<p>two</p>"))
			r.write(artifactBlock("", "Notes", "<p>one</p>"))
			if tc.settle {
				r.settle()
			} else {
				r.wait(`created "Notes"`)
			}
			r.o.Close()
			if err := r.st.Close(); err != nil {
				t.Fatal(err)
			}
			downgradeTo137(t, r.db)

			// Written while the server was down for the upgrade.
			later := time.Now().UTC().Add(5 * time.Second)
			r.writeAt(later, artifactBlock("", "While down", "<p>new</p>"))
			r.open()
			r.attach()
			r.settleAt(later.Add(time.Second))
			r.want("after the upgrade", "Notes v1 <p>one</p>", "Plan v2 <p>two</p>", "While down v1 <p>new</p>")
			r.attach()
			r.settleAt(later.Add(2 * time.Second))
			r.want("after another restart", "Notes v1 <p>one</p>", "Plan v2 <p>two</p>", "While down v1 <p>new</p>")
		})
	}
}

// downgradeTo137 takes migrations 0138 and 0139 back, so that Open applies them
// again. What later ones add says nothing about replies and stays.
func downgradeTo137(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, stmt := range []string{
		`DROP TABLE reply_capture`,
		`ALTER TABLE run DROP COLUMN captured_until`,
		`ALTER TABLE run DROP COLUMN transport`,
		`DROP TABLE claude_token_retirement`,
		`ALTER TABLE runner DROP COLUMN own_machine`,
		`DELETE FROM schema_migrations WHERE version IN (138, 139, 141)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// A block whose file is on a runner that went away waits for the runner. The
// block after it stays behind it, so the versions keep their order.
func TestArtifactBlockWaitsForItsRunner(t *testing.T) {
	o, st := newTestOrchestrator(t)
	o.timing.tailTick = 10 * time.Millisecond
	ctx := context.Background()
	rec, err := st.CreateRunner(ctx, store.RunnerRecord{Name: "far", TokenSHA256: "a"})
	if err != nil {
		t.Fatal(err)
	}
	createRunnerTask(t, st, "tsk_far", rec.ID, "/srv/repo", model.TaskRunning, time.Now().UTC())
	mustCreateRunRow(t, st, "run_far", "tsk_far", rec.ID)
	text := "````delta-agent:artifact\nkey: plan\ntype: doc\ntitle: Plan\nfile: plan.html\n````\n\n" + artifactBlock("plan", "Plan", "<p>two</p>")
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.captureArtifacts(ctx, "tsk_far", replyRef{runID: "run_far", sourceKey: "a1:0", at: time.Now().UTC()}, text)
	}()
	select {
	case <-done:
		t.Fatalf("the block did not wait for its runner: %q", statusLines(t, o, "tsk_far"))
	case <-time.After(100 * time.Millisecond):
	}
	connectRecoveryRunner(t, o, rec.ID, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.FileReadResponse{Data: []byte("<p>one</p>")})
	}))
	select {
	case <-done:
	case <-time.After(testWaitBound(t)):
		t.Fatal("the block still waits after its runner came back")
	}
	a, err := st.GetArtifactByKey(ctx, "tsk_far", "plan")
	if err != nil || a.Version != 2 || a.HTML != "<p>two</p>" {
		t.Fatalf("artifact = %+v, %v; want version 2 with the second block", a, err)
	}
}
