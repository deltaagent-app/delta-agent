package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func lastSeq(t *testing.T, o *Orchestrator, owner, thread string) int64 {
	t.Helper()
	m := must(o.GetThread(t.Context(), owner, thread))(t).Messages
	return m[len(m)-1].Seq
}

func wantUnread(t *testing.T, o *Orchestrator, owner, thread, when string, want bool) {
	t.Helper()
	if got := threadNow(t, o, owner, thread).Unread; got != want {
		t.Fatalf("%s: unread %v, want %v", when, got, want)
	}
}

func TestThreadUnread(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	other := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	read := func(seq int64, opened bool) {
		t.Helper()
		must(o.ReadThread(ctx, chatOwner, thread, seq, opened))(t)
	}
	unread := func(when string, want bool) { t.Helper(); wantUnread(t, o, chatOwner, thread, when, want) }
	unread("a new thread", false)

	writes(t, o, chatOwner, thread, whichFormat)
	unread("a reply", true)
	first := lastSeq(t, o, chatOwner, thread)
	writes(t, o, chatOwner, other, "Fine.")
	order := func() []string { t.Helper(); return idsOf(must(o.ListThreads(ctx, chatOwner, ThreadQuery{}))(t)) }
	before, at := order(), threadNow(t, o, chatOwner, thread).LastActivityAt
	time.Sleep(2 * time.Millisecond)

	seen, stop := o.bus.Subscribe()
	defer stop()
	told := func() (n int) {
		for {
			select {
			case e := <-seen:
				if e.Type == events.ThreadUpdated && e.ThreadID == thread && e.ThreadOwner == chatOwner {
					n++
				}
			default:
				return n
			}
		}
	}
	read(first, true)
	unread("opened", false)
	read(first, false)
	if n := told(); n != 1 {
		t.Fatalf("open pages told %d times of one read", n)
	}
	wantState(t, o, chatOwner, thread, "reading ends no reason", model.NeedsReply)

	for range 2 {
		must(o.UnreadThread(ctx, chatOwner, thread))(t)
	}
	unread("marked", true)
	if n := told(); n != 1 {
		t.Fatalf("open pages told %d times of one mark", n)
	}
	read(first, false)
	unread("marked, while a window shows it", true)
	read(first, true)
	unread("marked, then opened", false)
	if th := threadNow(t, o, chatOwner, thread); !th.LastActivityAt.Equal(at) || !slices.Equal(order(), before) {
		t.Fatalf("reading moved it: %v, was %v", order(), before)
	}

	// A reply that arrived after what the window showed stays unread.
	must(o.UnreadThread(ctx, chatOwner, thread))(t)
	writes(t, o, chatOwner, thread, "Done.")
	read(first, false)
	unread("an older look", true)
	read(lastSeq(t, o, chatOwner, thread), false)
	unread("writing took the mark off, the window saw the reply", false)

	// The person's own message and a failed turn are no reply.
	writes(t, o, chatOwner, thread, "")
	unread("a failed reply", false)

	if _, err := o.ReadThread(ctx, chatOwner, thread, -1, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a negative seq: %v", err)
	}
	if _, err := o.ReadThread(ctx, "usr_other", thread, 1, true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("someone else reads it: %v", err)
	}
	if _, err := o.UnreadThread(ctx, "usr_other", thread); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("someone else marks it: %v", err)
	}
}

func TestThreadUnreadByTurnsNobodyTyped(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	l := holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	id := startTasks(t, o, chatOwner, thread, w.project.ID, "One")[0]
	waitTurnSlots(t, o)
	must(o.ReadThread(ctx, chatOwner, thread, lastSeq(t, o, chatOwner, thread), true))(t)
	wantUnread(t, o, chatOwner, thread, "read", false)

	says(o, "It is ready for you.")
	inWork(t, o, id, model.TaskReview)
	l.pass()
	settledTurns(t, o, chatOwner, thread)
	waitTurnSlots(t, o)
	if auto := automatic(l.view(chatOwner, thread)); len(auto) != 1 {
		t.Fatalf("automatic turns %+v", auto)
	}
	wantUnread(t, o, chatOwner, thread, "a reply to task news", true)
}

func TestStoppedReplyIsNotUnread(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	started := make(chan struct{})
	o.turns.run = func(ctx context.Context, _ []turnText, draft func(string)) (string, *model.Usage, error) {
		draft("Half a")
		close(started)
		<-ctx.Done()
		return "", nil, ctx.Err()
	}
	m := must(o.StartThreadTurn(ctx, chatOwner, thread, newTestKey(), "Go on.", 0))(t)
	<-started
	must(o.StopThreadTurn(ctx, chatOwner, thread, m.Seq))(t)
	waitTurnSlots(t, o)
	wantUnread(t, o, chatOwner, thread, "stopped by the person", false)
}
