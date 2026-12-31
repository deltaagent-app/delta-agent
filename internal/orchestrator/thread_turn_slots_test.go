package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// fullOfTasks is a server whose running tasks fill every slot. A turn runs
// until it is stopped or an answer is sent on the channel; an empty
// answer fails the turn.
func fullOfTasks(t *testing.T) (*Orchestrator, chan string) {
	t.Helper()
	o, st := newTestOrchestrator(t)
	o.setConfigForTest(func(c *config.Config) { c.Queue.MaxConcurrent = 2 })
	now := time.Now().UTC()
	for _, id := range []string{"tsk_one", "tsk_two"} {
		createTestTask(t, st, id, model.TaskRunning)
		if err := st.CreateRun(t.Context(), model.Run{ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	answers := make(chan string)
	o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case answer := <-answers:
			if answer == "" {
				return "", nil, errors.New("no answer")
			}
			return answer, nil, nil
		}
	}
	if got := slotsInUse(t, o); got != 2 {
		t.Fatalf("the tasks hold %d slots, want 2", got)
	}
	return o, answers
}

// asPerson is ctx of a request from a person's own signed-in session.
func asPerson(ctx context.Context) context.Context {
	return WithSourceReader(ctx, SourceReader{Reaches: everyProject.Reaches, SignedIn: true})
}

func sendAs(ctx context.Context, o *Orchestrator, thread string) (model.AgentMessage, error) {
	return o.StartThreadTurn(ctx, chatOwner, thread, newTestKey(), "Stop everything.", 0)
}

func wantFull(t *testing.T, what string, err error) {
	t.Helper()
	var full *QueueFullError
	if !errors.As(err, &full) || full.Message != "all local slots in use" {
		t.Fatalf("%s: %v, want the queue to be full", what, err)
	}
}

// wantTurns checks the places held by messages and that the queue counts
// slots without them.
func wantTurns(t *testing.T, o *Orchestrator, person, shared, slots int) {
	t.Helper()
	o.mu.Lock()
	gotPerson, gotShared := o.personTurns, o.turnSlots
	o.mu.Unlock()
	if gotPerson != person || gotShared != shared {
		t.Fatalf("%d kept places and %d shared slots held by turns, want %d and %d", gotPerson, gotShared, person, shared)
	}
	if got := slotsInUse(t, o); got != slots {
		t.Fatalf("the queue counts %d slots, want %d", got, slots)
	}
}

// Running tasks fill every slot: a person's message starts all the same, up to
// the bound, and each way a turn ends gives its place back.
func TestPersonMessageWhileTasksFillSlots(t *testing.T) {
	o, answers := fullOfTasks(t)
	ctx := asPerson(t.Context())
	var threads []string
	var sent []model.AgentMessage
	for range maxPersonTurns {
		id := testThread(t, o)
		m, err := sendAs(ctx, o, id)
		if err != nil {
			t.Fatalf("a person's message: %v", err)
		}
		threads, sent = append(threads, id), append(sent, m)
	}
	wantTurns(t, o, maxPersonTurns, 0, 2)
	over := testThread(t, o)
	_, err := sendAs(ctx, o, over)
	wantFull(t, "a message over the bound", err)

	last := len(threads) - 1
	ends := []struct {
		state string
		end   func()
	}{
		{model.TurnCancelled, func() {
			if _, err := o.StopThreadTurn(ctx, chatOwner, threads[last], sent[last].Seq); err != nil {
				t.Fatal(err)
			}
		}},
		// One turn is left running at a time, so the answer is its own.
		{model.TurnCompleted, func() { answers <- "Stopped." }},
		{model.TurnFailed, func() { answers <- "" }},
	}
	for i := range last {
		if _, err := o.StopThreadTurn(ctx, chatOwner, threads[i], sent[i].Seq); err != nil {
			t.Fatal(err)
		}
	}
	wantTurns(t, o, 1, 0, 2)
	for _, e := range ends {
		e.end()
		ms := settledThread(t, o, threads[last])
		// A completed turn ends with its reply.
		if got := ms[sent[last].Seq-1].State; string(got) != e.state {
			t.Fatalf("the turn ended %q, want %q", got, e.state)
		}
		waitUntil(t, "a "+e.state+" turn kept its place", func() bool {
			o.mu.Lock()
			defer o.mu.Unlock()
			return o.personTurns == 0
		})
		wantTurns(t, o, 0, 0, 2)
		if sent[last], err = sendAs(ctx, o, threads[last]); err != nil {
			t.Fatalf("after a %s turn: %v", e.state, err)
		}
	}
}

// Everything that is not surely a person waits for a shared slot, also while
// the places kept for people are free.
func TestAutomaticTurnsWaitWhileTasksFillSlots(t *testing.T) {
	o, _ := fullOfTasks(t)
	ctx := t.Context()
	thread := testThread(t, o)
	_, err := sendAs(WithSourceReader(ctx, everyProject), o, thread)
	wantFull(t, "a message sent with a token", err)
	_, err = sendAs(ctx, o, thread)
	wantFull(t, "a message from an unknown sender", err)
	// Even with a signed-in person in the context: it is not their message.
	news := []model.AgentFollowUp{{ThreadID: thread, TaskID: "tsk_one", RunID: "run_tsk_one", Event: model.FollowUpReview}}
	wantFull(t, "an automatic turn", o.startFollowUpTurn(asPerson(ctx), chatOwner, thread, news))
	s := addSchedule(t, o, chatOwner, thread, weeklyInput())
	_, err = o.RunAgentSchedule(asPerson(ctx), chatOwner, thread, s.ID)
	wantFull(t, "a scheduled question", err)
	wantTurns(t, o, 0, 0, 2)
}

// A message takes a shared slot while one is free, and gives back that one
// also when the queue filled up meanwhile. A pause holds the kept places too.
func TestPersonMessageTakesASharedSlotFirst(t *testing.T) {
	o, _ := fullOfTasks(t)
	ctx := asPerson(t.Context())
	o.setConfigForTest(func(c *config.Config) { c.Queue.MaxConcurrent = 3 })
	first, second := testThread(t, o), testThread(t, o)
	a, err := sendAs(ctx, o, first)
	if err != nil {
		t.Fatal(err)
	}
	wantTurns(t, o, 0, 1, 3)
	b, err := sendAs(ctx, o, second)
	if err != nil {
		t.Fatal(err)
	}
	wantTurns(t, o, 1, 1, 3)
	if _, err := o.StopThreadTurn(ctx, chatOwner, first, a.Seq); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, o, 1, 0, 2)
	if _, err := o.StopThreadTurn(ctx, chatOwner, second, b.Seq); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, o, 0, 0, 2)

	o.setConfigForTest(func(c *config.Config) { c.Queue.MaxConcurrent = 2 })
	if _, err := o.Pause(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}
	var paused *PausedError
	if _, err := sendAs(ctx, o, first); !errors.As(err, &paused) {
		t.Fatalf("under a pause: %v", err)
	}
	wantTurns(t, o, 0, 0, 2)
}

// Messages sent at the same moment cannot both take the last place.
func TestPersonMessagesRaceForTheLastPlace(t *testing.T) {
	o, _ := fullOfTasks(t)
	ctx := asPerson(t.Context())
	for range maxPersonTurns - 1 {
		if _, err := sendAs(ctx, o, testThread(t, o)); err != nil {
			t.Fatal(err)
		}
	}
	threads := []string{testThread(t, o), testThread(t, o)}
	errs := make([]error, len(threads))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, id := range threads {
		wg.Go(func() {
			<-start
			_, errs[i] = sendAs(ctx, o, id)
		})
	}
	close(start)
	wg.Wait()
	if errs[0] != nil {
		errs[0], errs[1] = errs[1], errs[0]
	}
	if errs[0] != nil {
		t.Fatalf("neither message started: %v, %v", errs[0], errs[1])
	}
	wantFull(t, "the other message", errs[1])
	wantTurns(t, o, maxPersonTurns, 0, 2)
}

func waitUntil(t *testing.T, otherwise string, ok func() bool) {
	t.Helper()
	for bound := time.Now().Add(time.Minute); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(bound) {
			t.Fatal(otherwise)
		}
	}
}
