package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// saveNote saves a note as a turn of the thread does: an action that runs and
// then carries it out.
func saveNote(s *Store, t *testing.T, owner, thread string, n model.AgentNote, limit int) (string, error) {
	t.Helper()
	ctx := t.Context()
	m, _, err := s.StartThreadTurn(ctx, owner, thread, newKey(), "Remember it", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, added, err := s.AddAgentAction(ctx, owner, thread, noteKey(n.Text), model.AgentAction{Turn: m.Seq, Name: "save_note", Title: "Note",
		Input: []byte(`{"text":"` + n.Text + `"}`), ProjectID: n.ProjectID})
	if err != nil || !added || act.State != model.ActionRunning {
		t.Fatalf("action %+v, %v, %v", act, added, err)
	}
	id, saved := s.SaveAgentNote(ctx, owner, thread, act.ID, n, limit)
	if saved != nil {
		if _, err := s.MoveAgentAction(ctx, owner, thread, act.ID, model.ActionRunning, model.ActionFailed, "", "no"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.FinishThreadTurn(ctx, owner, thread, m.Seq, model.TurnCompleted, "Reply"); err != nil {
		t.Fatal(err)
	}
	return id, saved
}

// noteKey is a fingerprint, as the orchestrator makes one.
func noteKey(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

var keys int

func newKey() string { keys++; return fmt.Sprintf("note%d", keys) }

func mustSaveNote(t *testing.T, s *Store, owner, thread, text, project string) string {
	t.Helper()
	id, err := saveNote(s, t, owner, thread, model.AgentNote{Text: text, ProjectID: project}, 100)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func noteTexts(t *testing.T, s *Store, owner, agent string) string {
	t.Helper()
	notes, _, err := s.AgentNotes(t.Context(), owner, agent)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, n := range notes {
		out = append(out, n.Text)
	}
	return strings.Join(out, ",")
}

// A note is kept once per project, within the limit, and only while notes are
// on. The action that saved it does not keep the text, and one that saved
// nothing is still open.
func TestAgentNotesAreSavedOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	th := threadWith(t, s, op, "Week", "")
	id := mustSaveNote(t, s, op, th.ID, "Fridays", "")
	acts, err := s.AgentActions(ctx, op, th.ID)
	if err != nil || len(acts) != 1 || acts[0].State != model.ActionDone || acts[0].TargetID != id || string(acts[0].Input) != "{}" {
		t.Fatalf("actions %+v, %v", acts, err)
	}
	if _, err := s.SaveAgentNote(ctx, op, th.ID, acts[0].ID, model.AgentNote{Text: "Again"}, 100); !errors.Is(err, ErrActionState) {
		t.Fatalf("carried out twice: %v", err)
	}
	if _, err := saveNote(s, t, op, threadWith(t, s, op, "Next", "").ID, model.AgentNote{Text: "Fridays"}, 100); !errors.Is(err, ErrNoteExists) {
		t.Fatalf("the same note: %v", err)
	}
	mustSaveNote(t, s, op, threadWith(t, s, op, "Project", "").ID, "Fridays", "prj_a")
	if _, err := saveNote(s, t, op, th.ID, model.AgentNote{Text: "Third"}, 2); !errors.Is(err, ErrNotesFull) {
		t.Fatalf("over the limit: %v", err)
	}
	if err := s.SetAgentNotes(ctx, op, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := saveNote(s, t, op, th.ID, model.AgentNote{Text: "Off"}, 100); !errors.Is(err, ErrNotesOff) {
		t.Fatalf("switched off: %v", err)
	}
	notes, on, err := s.AgentNotes(ctx, op, "")
	if err != nil || on || len(notes) != 2 {
		t.Fatalf("switched off: %+v, %v, %v", notes, on, err)
	}
	for range 2 {
		if err := s.SetAgentNotes(ctx, op, "", true); err != nil {
			t.Fatal(err)
		}
	}
	if _, on, err := s.AgentNotes(ctx, op, ""); err != nil || !on {
		t.Fatalf("switched on: %v, %v", on, err)
	}
	// An edit does not make two the same.
	if _, err := s.UpdateAgentNote(ctx, op, "", model.AgentNote{ID: id, Text: "Fridays", ProjectID: "prj_a"}); !errors.Is(err, ErrNoteExists) {
		t.Fatalf("edited into another: %v", err)
	}
	if n, err := s.UpdateAgentNote(ctx, op, "", model.AgentNote{ID: id, Text: "Mondays"}); err != nil || n.Text != "Mondays" || n.ThreadID != th.ID {
		t.Fatalf("edited %+v, %v", n, err)
	}
	// Deleted, the same can be noted again in that thread.
	mustSaveNote(t, s, op, th.ID, "Tuesdays", "")
	if n, err := s.DeleteAgentNotes(ctx, op, ""); err != nil || n != 3 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	mustSaveNote(t, s, op, th.ID, "Tuesdays", "")
	if err := s.DeleteAgentNote(ctx, op, "", id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted twice: %v", err)
	}
}

// Everyone has notes of their own with a shared agent, and no call with one
// person's name reaches those of another.
func TestAgentNotesArePersonal(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	bob, cas := shareUser(t, s, "bob"), shareUser(t, s, "cas")
	a := sharedAgent(t, s, op, "Lead", "")
	ids := map[string]string{}
	threads := map[string]string{}
	for _, person := range []string{op, bob} {
		threads[person] = threadWith(t, s, person, "Week", a.ID).ID
		ids[person] = mustSaveNote(t, s, person, threads[person], "Same words", "")
	}
	builtin := threadWith(t, s, bob, "Built-in", "").ID
	mustSaveNote(t, s, bob, builtin, "Same words", "")
	if err := s.SetAgentNotes(ctx, op, a.ID, false); err != nil {
		t.Fatal(err)
	}
	if notes, on, err := s.AgentNotes(ctx, bob, a.ID); err != nil || !on || len(notes) != 1 || notes[0].ID != ids[bob] {
		t.Fatalf("bob: %+v, %v, %v", notes, on, err)
	}
	if notes, on, err := s.AgentNotes(ctx, cas, a.ID); err != nil || !on || len(notes) != 0 {
		t.Fatalf("cas: %+v, %v, %v", notes, on, err)
	}
	for _, person := range []string{op, cas} {
		if err := s.DeleteAgentNote(ctx, person, a.ID, ids[bob]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s deleted it: %v", person, err)
		}
		if _, err := s.UpdateAgentNote(ctx, person, a.ID, model.AgentNote{ID: ids[bob], Text: "Mine"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s changed it: %v", person, err)
		}
		if notes, err := s.ThreadNotes(ctx, person, threads[bob]); err != nil || len(notes) != 0 {
			t.Errorf("%s reads %+v, %v", person, notes, err)
		}
		if err := s.DeleteThreadAndNotes(ctx, person, threads[bob]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s deleted the thread: %v", person, err)
		}
	}
	if n, err := s.DeleteAgentNotes(ctx, op, a.ID); err != nil || n != 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if got := noteTexts(t, s, bob, a.ID) + "|" + noteTexts(t, s, bob, ""); got != "Same words|Same words" {
		t.Fatalf("bob has %s", got)
	}
	if held, err := s.AgentsWithNotes(ctx, bob); err != nil || len(held) != 1 || held[0].AgentID != a.ID || held[0].Notes != 1 {
		t.Fatalf("agents with notes %+v, %v", held, err)
	}
	if held, err := s.AgentsWithNotes(ctx, op); err != nil || len(held) != 0 {
		t.Fatalf("agents with notes %+v, %v", held, err)
	}
}

// A deleted note is gone from the database file and the write-ahead log,
// however it was deleted, and nothing else goes with it.
func TestDeletingAgentNotesErasesThem(t *testing.T) {
	const op, kept = model.ActorOperator, "numbatnote4408"
	type place struct {
		s                *Store
		bob, agent       string
		thread, id, word string
	}
	for name, remove := range map[string]func(*testing.T, place) error{
		"the note": func(t *testing.T, p place) error { return p.s.DeleteAgentNote(t.Context(), p.bob, p.agent, p.id) },
		"all notes": func(t *testing.T, p place) error {
			n, err := p.s.DeleteAgentNotes(t.Context(), p.bob, p.agent)
			if n != 1 {
				t.Errorf("deleted %d", n)
			}
			return err
		},
		"an edit": func(t *testing.T, p place) error {
			_, err := p.s.UpdateAgentNote(t.Context(), p.bob, p.agent, model.AgentNote{ID: p.id, Text: "Other"})
			return err
		},
		"the thread": func(t *testing.T, p place) error { return p.s.DeleteThreadAndNotes(t.Context(), p.bob, p.thread) },
		"the agent": func(t *testing.T, p place) error {
			_, _, err := p.s.DeleteThreadAgent(t.Context(), op, p.agent)
			return err
		},
		"the account": func(t *testing.T, p place) error { return p.s.DeleteUser(t.Context(), p.bob) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := t.Context()
			p := place{s: s, bob: shareUser(t, s, "bob"), agent: sharedAgent(t, s, op, "Lead", "").ID, word: "quokkanote3307"}
			mustSaveNote(t, s, op, threadWith(t, s, op, "Week", "").ID, kept, "")
			p.thread = threadWith(t, s, p.bob, "Week", p.agent).ID
			p.id = mustSaveNote(t, s, p.bob, p.thread, p.word, "")
			if onDisk(t, s, p.word) == 0 {
				t.Fatal("the note is not on disk: the check below would prove nothing")
			}
			if err := remove(t, p); err != nil {
				t.Fatal(err)
			}
			if n := onDisk(t, s, p.word); n != 0 {
				t.Errorf("on disk %d times", n)
			}
			if got := noteTexts(t, s, op, ""); got != kept {
				t.Errorf("the other note: %q", got)
			}
			var keys int
			if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM agent_action WHERE idempotency_key = ?`, noteKey(p.word)).Scan(&keys); err != nil {
				t.Fatal(err)
			}
			if name != "an edit" && keys != 0 {
				t.Error("the fingerprint of the text is still there")
			}
			if err := s.integrityCheck(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Deleting a thread alone keeps the notes made in it, and they forget it.
func TestAgentNotesOutliveTheirThread(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	th := threadWith(t, s, op, "Week", "")
	mustSaveNote(t, s, op, th.ID, "Fridays", "")
	if err := s.SetTurnNotes(ctx, op, th.ID, 1, model.NotesUsed{Used: 2, LeftOut: 1}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.TurnNotes(ctx, op, th.ID); err != nil || got[1] != (model.NotesUsed{Used: 2, LeftOut: 1}) {
		t.Fatalf("turn notes %v, %v", got, err)
	}
	if got, err := s.TurnNotes(ctx, "usr_other", th.ID); err != nil || len(got) != 0 {
		t.Fatalf("for somebody else %v, %v", got, err)
	}
	if err := s.DeleteThread(ctx, op, th.ID); err != nil {
		t.Fatal(err)
	}
	if notes, _, err := s.AgentNotes(ctx, op, ""); err != nil || len(notes) != 1 || notes[0].ThreadID != "" {
		t.Fatalf("notes %+v, %v", notes, err)
	}
}

// The upgrade of a database with agents and threads: notes are on for
// everyone whatever the retired consent said, and a note from an earlier
// conversation has to wait, as nothing recorded what its replies read.
func TestAgentNotesUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "notes.db")
	old := openSchema(t, path, 109)
	for _, q := range []string{
		`INSERT INTO app_user(id, username, role, created_at, updated_at) VALUES ('usr_bob', 'bob', 'operator', 1, 1)`,
		`INSERT INTO thread_agent(id, owner_user_id, name, instructions, shared, created_at, updated_at) VALUES ('agt_op', NULL, 'Lead', '', 1, 1, 1)`,
		`INSERT INTO agent_thread(id, owner_user_id, title, agent_id, share_memory, created_at, updated_at) VALUES
			('thr_op', NULL, 'Plain', NULL, 1, 1, 1), ('thr_bob', 'usr_bob', 'His', 'agt_op', 0, 2, 2)`,
		`INSERT INTO agent_message(thread_id, seq, turn, role, client_id, content, state, created_at) VALUES
			('thr_op', 1, 1, 'user', 'c1', 'Hi', 'completed', 1), ('thr_op', 2, 1, 'assistant', NULL, 'Hello', NULL, 1)`,
	} {
		if _, err := old.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const op = model.ActorOperator
	if marked, err := s.TaskOutputTurns(ctx, op, "thr_op"); err != nil || len(marked) != 1 || !marked[1] {
		t.Fatalf("marked %v, %v", marked, err)
	}
	for person, agent := range map[string]string{op: "", "usr_bob": "agt_op"} {
		if notes, on, err := s.AgentNotes(ctx, person, agent); err != nil || !on || len(notes) != 0 {
			t.Errorf("%s: %+v, %v, %v", person, notes, on, err)
		}
	}
	mustSaveNote(t, s, "usr_bob", "thr_bob", "Fridays", "")
	if err := s.integrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
}
