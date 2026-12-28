package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSubtaskQueries(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	create := func(id, parent, key string, status model.TaskStatus, offset time.Duration) {
		t.Helper()
		err := s.CreateTask(ctx, model.Task{
			ID: id, Title: "title " + id, Prompt: "p", RepoPath: "/repo", AgentKind: "claude",
			Status: status, ParentID: parent, SubtaskKey: key,
			CreatedAt: base.Add(offset), UpdatedAt: base.Add(offset),
		})
		if err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
	}
	create("tsk_parent", "", "", model.TaskWaiting, 0)
	create("tsk_other", "", "", model.TaskReview, time.Second)
	// One subtask per state, in creation order; a follow-up shares the
	// parent but is not a subtask.
	states := []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskWaiting, model.TaskReview, model.TaskDone, model.TaskFailed, model.TaskStopped,
	}
	for i, status := range states {
		create("tsk_sub_"+string(status), "tsk_parent", "k"+string(status), status, time.Duration(10+i)*time.Second)
	}
	create("tsk_followup", "tsk_parent", "", model.TaskRunning, time.Minute)
	create("tsk_other_sub", "tsk_other", "x", model.TaskReview, 2*time.Minute)

	open, err := s.CountOpenSubtasks(ctx, "tsk_parent")
	if err != nil {
		t.Fatalf("CountOpenSubtasks: %v", err)
	}
	if open != 5 {
		t.Fatalf("open subtasks = %d, want 5 (queued, starting, running, needs_input, waiting)", open)
	}
	if n, err := s.CountOpenSubtasks(ctx, "tsk_other"); err != nil || n != 0 {
		t.Fatalf("open subtasks of a parent whose only subtask is in review = %d, %v", n, err)
	}
	if n, err := s.CountOpenSubtasks(ctx, ""); err != nil || n != 0 {
		t.Fatalf("open subtasks of no parent = %d, %v", n, err)
	}

	byParent, err := s.ListSubtasksOf(ctx, []string{"tsk_parent", "tsk_other", "tsk_sub_running"})
	if err != nil {
		t.Fatalf("ListSubtasksOf: %v", err)
	}
	if len(byParent) != 2 {
		t.Fatalf("parents with subtasks = %d, want 2: %v", len(byParent), byParent)
	}
	subs := byParent["tsk_parent"]
	if len(subs) != len(states) {
		t.Fatalf("subtasks of the parent = %d, want %d (the follow-up is not one)", len(subs), len(states))
	}
	for i, status := range states {
		if subs[i].Status != status || subs[i].SubtaskKey != "k"+string(status) {
			t.Fatalf("subtask %d = %s/%s, want %s in creation order", i, subs[i].Status, subs[i].SubtaskKey, status)
		}
	}
	if got := byParent["tsk_other"]; len(got) != 1 || got[0].ID != "tsk_other_sub" {
		t.Fatalf("subtasks of the other parent = %+v", got)
	}

	titles, err := s.TaskTitles(ctx, "", []string{"tsk_parent", "tsk_missing"})
	if err != nil {
		t.Fatalf("TaskTitles: %v", err)
	}
	if len(titles) != 1 || titles["tsk_parent"] != "title tsk_parent" {
		t.Fatalf("titles = %v", titles)
	}
}

// A list longer than one read chunk still finds every family, each in
// creation order, and every handback.
func TestSubtaskReadsSpanChunks(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	create := func(id, parent, key string, offset time.Duration) {
		t.Helper()
		err := s.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "p", RepoPath: "/repo", AgentKind: "claude",
			Status: model.TaskRunning, ParentID: parent, SubtaskKey: key,
			CreatedAt: base.Add(offset), UpdatedAt: base.Add(offset),
		})
		if err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
	}
	create("tsk_first", "", "", 0)
	create("tsk_last", "", "", time.Second)
	create("tsk_first_sub", "tsk_first", "a", 2*time.Second)
	create("tsk_last_sub2", "tsk_last", "b", 4*time.Second)
	create("tsk_last_sub1", "tsk_last", "a", 3*time.Second)

	// tsk_first opens the first chunk and tsk_last sits past it.
	ids := []string{"tsk_first"}
	for i := 0; len(ids) < readChunk+10; i++ {
		ids = append(ids, fmt.Sprintf("tsk_absent_%d", i))
	}
	ids = append(ids, "tsk_last")

	byParent, err := s.ListSubtasksOf(ctx, ids)
	if err != nil {
		t.Fatalf("ListSubtasksOf: %v", err)
	}
	if got := byParent["tsk_first"]; len(got) != 1 || got[0].ID != "tsk_first_sub" {
		t.Fatalf("first chunk family = %+v", got)
	}
	if got := byParent["tsk_last"]; len(got) != 2 || got[0].ID != "tsk_last_sub1" || got[1].ID != "tsk_last_sub2" {
		t.Fatalf("later chunk family = %+v, want both in creation order", got)
	}

	at := base.Add(time.Minute).Truncate(time.Millisecond)
	if err := s.MarkHandedBack(ctx, []string{"tsk_first_sub", "tsk_last_sub2"}, at); err != nil {
		t.Fatalf("MarkHandedBack: %v", err)
	}
	// The same spread for the handbacks: one sent subtask in each chunk.
	subIDs := make([]string, 0, len(ids)+2)
	subIDs = append(subIDs, "tsk_first_sub")
	subIDs = append(subIDs, ids[1:len(ids)-1]...)
	subIDs = append(subIDs, "tsk_last_sub1", "tsk_last_sub2")
	handed, err := s.HandedBackAt(ctx, subIDs)
	if err != nil {
		t.Fatalf("HandedBackAt: %v", err)
	}
	if len(handed) != 2 || !handed["tsk_first_sub"].Equal(at) || !handed["tsk_last_sub2"].Equal(at) {
		t.Fatalf("handbacks = %v, want the two sent subtasks at %v", handed, at)
	}
}
