package store

import (
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func questionRow(t *testing.T, s *Store, id string, status model.TaskStatus, q *model.TaskQuestion) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.CreateTask(t.Context(), model.Task{ID: id, Title: id, Prompt: "p", RepoPath: "/repo", AgentKind: "claude",
		Status: status, Question: q, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}

// Each writer changes its own fields, and a task that is no question stays none.
func TestPatchTaskQuestion(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	questionRow(t, s, "tsk_q", model.TaskReview, &model.TaskQuestion{Text: "Where is \"it\"?", Follows: "tsk_before"})
	questionRow(t, s, "tsk_work", model.TaskReview, nil)
	for _, id := range []string{"tsk_q", "tsk_work"} {
		if err := s.PatchTaskQuestion(ctx, id, TaskQuestionPatch{Commit: new("abc"), Pending: new("And why?")}); err != nil {
			t.Fatal(err)
		}
		if err := s.PatchTaskQuestion(ctx, id, TaskQuestionPatch{Held: new("changed"), Pending: new("")}); err != nil {
			t.Fatal(err)
		}
	}
	task, err := s.GetTask(ctx, "tsk_q")
	if err != nil || *task.Question != (model.TaskQuestion{Text: "Where is \"it\"?", Follows: "tsk_before", Commit: "abc", Held: "changed"}) {
		t.Fatalf("%+v, %v", task.Question, err)
	}
	if work, err := s.GetTask(ctx, "tsk_work"); err != nil || work.IsQuestion() {
		t.Fatalf("%+v, %v", work.Question, err)
	}
}

// Closing refuses what a person has, what still has a question to ask and what
// is not in review, also when it changed since it was read.
func TestCloseTaskQuestion(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	for id, c := range map[string]struct {
		status model.TaskStatus
		q      *model.TaskQuestion
		want   bool
	}{
		"tsk_ready":   {model.TaskReview, &model.TaskQuestion{Text: "q", Held: "no_answer"}, true},
		"tsk_person":  {model.TaskReview, &model.TaskQuestion{Text: "q", TakenOver: true}, false},
		"tsk_pending": {model.TaskReview, &model.TaskQuestion{Text: "q", Pending: "next"}, false},
		"tsk_running": {model.TaskRunning, &model.TaskQuestion{Text: "q"}, false},
		"tsk_work":    {model.TaskReview, nil, false},
	} {
		questionRow(t, s, id, c.status, c.q)
		got, err := s.CloseTaskQuestion(ctx, id)
		if err != nil || got != c.want {
			t.Errorf("%s: closed %v, %v", id, got, err)
		}
		task, err := s.GetTask(ctx, id)
		if err != nil || c.q != nil && (task.Question.Answered != c.want || c.want && task.Question.Held != "") {
			t.Errorf("%s: %+v, %v", id, task.Question, err)
		}
	}
}

// An answer is the agent's own words after the last message it got and after
// the last tool it used.
func TestQuestionAnswered(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	questionRow(t, s, "tsk_q", model.TaskReview, &model.TaskQuestion{Text: "q"})
	if err := s.CreateRun(ctx, model.Run{ID: "run_q", TaskID: "tsk_q", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		m    model.Message
		want bool
	}{
		{model.Message{Role: model.RoleUser, Kind: model.KindText, Content: "q"}, false},
		{model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: "I will look."}, true},
		{model.Message{Role: model.RoleAssistant, Kind: model.KindToolUse, Content: "Read"}, false},
		{model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: "Half an", Partial: true}, false},
		{model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: "  \n"}, false},
		{model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: "In a.go:1."}, true},
		{model.Message{Role: model.RoleSystem, Kind: model.KindStatus, Content: "note"}, true},
		{model.Message{Role: model.RoleUser, Kind: model.KindText, Content: "and why?"}, false},
	} {
		step.m.RunID, step.m.CreatedAt, step.m.SourceKey = "run_q", time.Now(), string(rune('a'+i))
		if _, err := s.AppendMessage(ctx, step.m); err != nil {
			t.Fatal(err)
		}
		if got, err := s.QuestionAnswered(ctx, "run_q"); err != nil || got != step.want {
			t.Errorf("after %q: %v, %v", step.m.Content, got, err)
		}
	}
	if got, err := s.QuestionAnswered(ctx, "run_none"); err != nil || got {
		t.Errorf("a run without messages: %v, %v", got, err)
	}
}

// A value that cannot be read still marks a question, and does not fail what
// looks at all of them.
func TestAnUnreadableQuestion(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	questionRow(t, s, "tsk_q", model.TaskReview, &model.TaskQuestion{Text: "q"})
	questionRow(t, s, "tsk_ended", model.TaskDone, &model.TaskQuestion{Text: "q"})
	if err := s.CreateRun(ctx, model.Run{ID: "run_e", TaskID: "tsk_ended", Attempt: 1, AgentKind: "claude", Status: model.RunEnded, WorktreePath: "/wt", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE task SET question = '{broken' WHERE id = 'tsk_q'`); err != nil {
		t.Fatal(err)
	}
	task, err := s.GetTask(ctx, "tsk_q")
	if err != nil || !task.IsQuestion() {
		t.Fatalf("%+v, %v", task, err)
	}
	ids, err := s.EndedQuestions(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || len(ids) != 1 || ids[0] != "tsk_ended" {
		t.Errorf("ended %v, %v", ids, err)
	}
	if ids, err := s.EndedQuestions(ctx, time.Now().Add(-time.Hour), 10); err != nil || len(ids) != 0 {
		t.Errorf("ended an hour ago %v, %v", ids, err)
	}
	if got, err := s.ListTasks(ctx, TaskFilter{Statuses: []model.TaskStatus{model.TaskReview}, ToReview: true}); err != nil || len(got) != 0 {
		t.Errorf("to review %+v, %v", got, err)
	}
}
