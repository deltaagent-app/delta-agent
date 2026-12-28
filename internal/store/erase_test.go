package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// onDisk counts word in the database file and its write-ahead log as they
// are on disk now: free pages and freed cells included, which a backup
// (VACUUM INTO) would leave out.
func onDisk(t *testing.T, s *Store, word string) int {
	t.Helper()
	n := 0
	for _, path := range []string{s.path, s.path + "-wal"} {
		raw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		n += bytes.Count(raw, []byte(word))
	}
	return n
}

// seeded is a thread seedThreads writes: its word and owner.
type seeded struct{ word, owner string }

// seedThreads writes a conversation per word the way the server does, the
// threads interleaved turn by turn, in order, so they share pages: every
// turn renames its thread and settles, rewriting rows, and some turns are
// long enough to spill onto overflow pages. It returns the thread of each
// word.
func seedThreads(t *testing.T, s *Store, threads ...seeded) map[string]string {
	t.Helper()
	ctx := t.Context()
	ids := map[string]string{}
	for _, th := range threads {
		created, err := s.CreateThread(ctx, th.owner, th.word+" opening title")
		if err != nil {
			t.Fatal(err)
		}
		ids[th.word] = created.ID
	}
	for turn := range 8 {
		for _, th := range threads {
			word, owner, id := th.word, th.owner, ids[th.word]
			body := fmt.Sprintf("%s turn %d %s", word, turn, strings.Repeat(word+" ", 1+turn*turn*20))
			m, _, err := s.StartThreadTurn(ctx, owner, id, fmt.Sprintf("c%d", turn), body, 0)
			if err != nil {
				t.Fatal(err)
			}
			title := fmt.Sprintf("%s title %d", word, turn)
			if _, _, err := s.UpdateThread(ctx, owner, id, ThreadPatch{Title: &title}); err != nil {
				t.Fatal(err)
			}
			state, answer := model.TurnCompleted, "answer to "+body
			if turn == 3 {
				state, answer = model.TurnFailed, ""
			}
			usage := &model.Usage{Model: "model-" + word, Input: 10}
			if _, _, err := s.SettleThreadTurn(ctx, owner, id, m.Seq, state, answer, "", TurnRecord{Usage: usage}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return ids
}

// Every table whose rows die with a thread is private: written with
// secure_delete on and cleared by erase. A new one must join privateTables.
func TestPrivateTablesCoverEveryThreadTable(t *testing.T) {
	s := newTestStore(t)
	rows, err := s.db.QueryContext(t.Context(), `SELECT m.name FROM sqlite_master m, pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND f."table" IN ('agent_thread', 'thread_agent', 'thread_agent_group') AND f.on_delete = 'CASCADE'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		n++
		if !slices.Contains(privateTables, name) {
			t.Errorf("%s dies with its thread, agent or group but is not in privateTables", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no table references agent_thread or thread_agent: the query proves nothing")
	}
}

// A thread's Work sources (its selection and what each turn read) are
// private: a rewritten turn record leaves no copy of the old one, erase
// clears the unused space of their pages, and deleting the thread leaves
// none of them on disk while another thread keeps its own.
func TestDeletingThreadsErasesWorkSources(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const (
		op        = model.ActorOperator
		gone      = "dingosource8812"
		kept      = "possumsource9923"
		rewritten = "bandicootold4471"
		inFree    = "echidnafree5582"
	)
	threads := map[string]string{}
	turns := map[string]int64{}
	for _, word := range []string{gone, kept} {
		th, err := s.CreateThread(ctx, op, "Week")
		if err != nil {
			t.Fatal(err)
		}
		threads[word] = th.ID
		sel := &model.ThreadSources{Projects: []string{"prj_" + word},
			Range: model.SourceRange{Preset: model.SourceThisWeek, Timezone: "Europe/Amsterdam"}}
		if _, _, err := s.SetThreadSources(ctx, op, th.ID, sel); err != nil {
			t.Fatal(err)
		}
		m, _, err := s.StartThreadTurn(ctx, op, th.ID, "c1", "What changed this week?", 0)
		if err != nil {
			t.Fatal(err)
		}
		turns[word] = m.Seq
		rec := &model.TurnSources{Projects: []model.TurnSourceProject{{ID: "prj_" + word,
			Cites: map[string]string{"ATL-1": "iss_" + word}}}, Bytes: 120}
		if err := s.RecordTurnSources(ctx, th.ID, m.Seq, rec); err != nil {
			t.Fatal(err)
		}
	}

	// Recording a turn again frees the old record's cell: zeroed, so once
	// the log is checkpointed the file holds no copy of it.
	long := &model.TurnSources{Projects: []model.TurnSourceProject{{ID: "prj_" + kept,
		Cites: map[string]string{"ATL-2": rewritten + strings.Repeat(" padding", 60)}}}, Bytes: 600}
	short := &model.TurnSources{Projects: []model.TurnSourceProject{{ID: "prj_" + kept,
		Cites: map[string]string{"ATL-1": "iss_" + kept}}}, Bytes: 120}
	for _, rec := range []*model.TurnSources{long, short} {
		if err := s.RecordTurnSources(ctx, threads[kept], turns[kept], rec); err != nil {
			t.Fatal(err)
		}
	}
	s.wipeLog(ctx)
	if n := onDisk(t, s, rewritten); n != 0 {
		t.Errorf("the rewritten turn record is on disk %d times", n)
	}

	// A cell freed without secure_delete in a Work sources page: erase
	// clears it with the rest of the private tables' unused space.
	for _, body := range []string{`{"projects":[{"id":"` + inFree + strings.Repeat(" padding", 60) + `"}]}`, `{"projects":[]}`} {
		if _, err := s.db.ExecContext(ctx, `UPDATE agent_turn_source SET sources_json = ? WHERE thread_id = ?`,
			body, threads[kept]); err != nil {
			t.Fatal(err)
		}
	}
	for _, word := range []string{gone, kept, inFree} {
		if onDisk(t, s, word) == 0 {
			t.Fatalf("the seeded database holds no %s: the checks below would prove nothing", word)
		}
	}

	if err := s.DeleteThread(ctx, op, threads[gone]); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{gone, inFree} {
		if n := onDisk(t, s, word); n != 0 {
			t.Errorf("%s is on disk %d times after the deletion", word, n)
		}
	}
	if got, err := s.ThreadSources(ctx, op, threads[kept]); err != nil || got == nil || got.Projects[0] != "prj_"+kept {
		t.Fatalf("the kept thread's selection %+v %v", got, err)
	}
}

// What a thread's agent did or proposed is private: it goes with the thread,
// from the disk too, while the issue it filed stays in Work.
func TestDeletingThreadsErasesActions(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op, gone, kept = model.ActorOperator, "quokkaaction3307", "numbataction4408"
	threads := map[string]string{}
	for _, word := range []string{gone, kept} {
		th, err := s.CreateThread(ctx, op, "Week")
		if err != nil {
			t.Fatal(err)
		}
		threads[word] = th.ID
		m, _, err := s.StartThreadTurn(ctx, op, th.ID, "c1", "File it", 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.MarkTurnUntrusted(ctx, op, th.ID, m.Seq); err != nil {
			t.Fatal(err)
		}
		a, added, err := s.AddAgentAction(ctx, op, th.ID, "key", model.AgentAction{Turn: m.Seq, Name: "create_issue", Title: word,
			Input: []byte(`{"title":"` + word + `"}`), Approval: model.ApprovalUntrusted})
		if err != nil || !added || a.State != model.ActionWaiting {
			t.Fatalf("add %+v, %v, %v", a, added, err)
		}
		if _, err := s.MoveAgentAction(ctx, op, th.ID, a.ID, model.ActionWaiting, model.ActionRunning, "", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MoveAgentAction(ctx, op, th.ID, a.ID, model.ActionRunning, model.ActionDone, "iss_"+word, ""); err != nil {
			t.Fatal(err)
		}
		// A second taker finds it gone from that state.
		if a, err := s.MoveAgentAction(ctx, op, th.ID, a.ID, model.ActionWaiting, model.ActionRunning, "", ""); !errors.Is(err, ErrActionState) || a.State != model.ActionDone {
			t.Fatalf("taken twice: %+v, %v", a, err)
		}
		if onDisk(t, s, word) == 0 {
			t.Fatalf("the database holds no %s: the check below would prove nothing", word)
		}
	}
	if err := s.DeleteThread(ctx, op, threads[gone]); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(t, s, gone); n != 0 {
		t.Errorf("the action is on disk %d times after the deletion", n)
	}
	if acts, err := s.AgentActions(ctx, op, threads[kept]); err != nil || len(acts) != 1 || acts[0].TargetID != "iss_"+kept {
		t.Fatalf("the kept thread's actions %+v, %v", acts, err)
	}
	if marked, err := s.UntrustedTurns(ctx, op, threads[gone]); err != nil || len(marked) != 0 {
		t.Fatalf("marks of the deleted thread %v, %v", marked, err)
	}
}

// A thread's files are private: removing one erases its text at once,
// leaving no copy in the database file or the write-ahead log, and
// deleting the thread erases the rest, gap copies included, while another
// thread keeps its own. Deleting the thread rewrites the files' page
// itself, so TestPrivateTablesCoverEveryThreadTable, not this test, keeps
// agent_file in privateTables.
func TestRemovingThreadFilesErasesThem(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	const (
		removed = "potoroofile3317"
		gone    = "dunnartfile8842"
		kept    = "wombatkept5520"
		inGap   = "quollgapfile6620"
	)
	ids := seedThreads(t, s, seeded{kept, op}, seeded{gone, op})
	file := func(thread, word string) *model.AgentFile {
		t.Helper()
		body := "name,value\n" + strings.Repeat(word+",1\n", 400)
		f, err := s.AddThreadFile(ctx, op, thread, NewThreadFile{Name: word + ".csv", Kind: "csv", Content: body,
			Size: int64(len(body))}, 5)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	extra := file(ids[kept], removed)
	file(ids[kept], kept)
	file(ids[gone], gone)
	for _, word := range []string{removed, gone, kept} {
		if onDisk(t, s, word) == 0 {
			t.Fatalf("the seeded database holds no %s: the checks below would prove nothing", word)
		}
	}

	if err := s.DeleteThreadFile(ctx, op, ids[kept], extra.ID); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(t, s, removed); n != 0 {
		t.Errorf("the removed file's text is on disk %d times", n)
	}

	plantInGap(t, s, "agent_file", inGap)
	s.ScrubCheckpoint(ctx)
	if onDisk(t, s, inGap) == 0 {
		t.Fatalf("%s is not on disk: the check below would prove nothing", inGap)
	}
	if err := s.DeleteThread(ctx, op, ids[gone]); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{gone, inGap} {
		if n := onDisk(t, s, word); n != 0 {
			t.Errorf("%s is on disk %d times after the deletion", word, n)
		}
	}
	if err := s.integrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	files, err := s.ThreadFileContents(ctx, op, ids[kept])
	if err != nil || len(files) != 1 || !strings.Contains(files[0].Content, kept) {
		t.Fatalf("the kept thread's files: %v, %+v", err, files)
	}
	if got := secureDelete(t, s); got != 0 {
		t.Errorf("secure_delete = %d afterwards, want the connection's 0 back", got)
	}
}

// Deleting a thread, or its owner's account, leaves none of its text in the
// database file or the write-ahead log, while the threads that stay keep
// theirs and the connection's secure_delete is off again.
func TestDeletingThreadsLeavesNoText(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	const (
		gone    = "quokkagone7731"
		account = "bilbyaccount4410"
		kept    = "wombatkept5520"
		plain   = "numbatplain6631"
	)
	op := model.ActorOperator
	ids := seedThreads(t, s, seeded{kept, op}, seeded{gone, op}, seeded{account, bob.ID}, seeded{plain, op})
	if _, err := s.CreateThread(ctx, bob.ID, account+" second thread"); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{gone, account, kept, plain} {
		if onDisk(t, s, word) == 0 {
			t.Fatalf("the seeded database holds no %s: the checks below would prove nothing", word)
		}
	}

	if err := s.DeleteThread(ctx, op, ids[gone]); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(t, s, gone); n != 0 {
		t.Errorf("the deleted thread's text is on disk %d times", n)
	}
	if err := s.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(t, s, account); n != 0 {
		t.Errorf("the deleted account's threads are on disk %d times", n)
	}
	if fi, err := os.Stat(s.path + "-wal"); err == nil && fi.Size() != 0 {
		t.Errorf("write-ahead log is %d bytes after the deletions, want truncated", fi.Size())
	}

	// The pages erase rewrote are still sound.
	if err := s.integrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := s.GetThread(ctx, op, ids[kept])
	if err != nil || len(view.Messages) != 15 || !strings.HasPrefix(view.Title, kept) {
		t.Fatalf("kept thread: %v, %+v", err, view)
	}
	if onDisk(t, s, kept) == 0 {
		t.Error("the kept thread's text is gone from disk")
	}
	if got := secureDelete(t, s); got != 0 {
		t.Errorf("secure_delete = %d after the deletions, want the connection's 0 back", got)
	}
	if err := s.DeleteThread(ctx, op, ids[gone]); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting it again: %v, want ErrNotFound", err)
	}
	if err := s.DeleteUser(ctx, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting the account again: %v, want ErrNotFound", err)
	}

	// A plain delete leaves the freed cells as they were and checkpoints
	// the same way, so the checks above could see a copy that outlived its
	// row. It comes last: its page merges copy other threads' cells too.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agent_thread WHERE id = ?`, ids[plain]); err != nil {
		t.Fatal(err)
	}
	s.ScrubCheckpoint(ctx)
	if onDisk(t, s, plain) == 0 {
		t.Error("a plain delete left no copy: the checks above prove nothing")
	}
}

func secureDelete(t *testing.T, s *Store) int {
	t.Helper()
	var v int
	if err := s.db.QueryRowContext(context.Background(), `PRAGMA secure_delete`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// secure_delete is on only inside the transaction that asked for it: a
// statement running beside thread writes and deletions never finds it on,
// and a transaction that fails or is cancelled puts it back too.
func TestSecureDeleteStaysInItsTransaction(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 4 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				th, err := s.CreateThread(ctx, op, fmt.Sprintf("worker %d thread %d", w, i))
				if err != nil {
					t.Error(err)
					return
				}
				m, _, err := s.StartThreadTurn(ctx, op, th.ID, "c", "question", 0)
				if err == nil {
					_, _, err = s.FinishThreadTurn(ctx, op, th.ID, m.Seq, model.TurnCompleted, "answer")
				}
				if err == nil {
					err = s.DeleteThread(ctx, op, th.ID)
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	for seen := 0; time.Now().Before(deadline); seen++ {
		if got := secureDelete(t, s); got != 0 {
			t.Errorf("observation %d found secure_delete = %d beside the writes", seen, got)
			break
		}
	}
	close(stop)
	wg.Wait()

	failed := errors.New("fail")
	if err := s.withSecureDelete(ctx, func(*sql.Tx) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("failing transaction: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	err := s.withSecureDelete(cctx, func(tx *sql.Tx) error {
		cancel()
		_, err := tx.ExecContext(cctx, `DELETE FROM agent_thread`)
		return err
	})
	if err == nil {
		t.Fatal("cancelled transaction committed")
	}
	if got := secureDelete(t, s); got != 0 {
		t.Errorf("secure_delete = %d after a failed and a cancelled transaction, want 0", got)
	}
}

// A backup reading on its own connection holds the write-ahead log: the
// deletion does not wait on it with the store's connection held, and the
// backup's end empties the log.
func TestErasureWaitsForTheBackupReader(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const gone = "echidnagone3301"
	op := model.ActorOperator
	// This order and these sizes make a page merge leave a copy of the
	// deleted thread in a page that keeps the other one: only the unused
	// space being cleared takes it out.
	ids := seedThreads(t, s, seeded{gone, op}, seeded{"keep", op})

	ro, done, err := s.openAside(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := ro.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM agent_message`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := s.DeleteThread(ctx, op, ids[gone]); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the deletion waited %v on the backup's reader", took)
	}
	if onDisk(t, s, gone) == 0 {
		t.Fatal("the text left the disk while a reader held the log: the check below would prove nothing")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	done()
	if n := onDisk(t, s, gone); n != 0 {
		t.Errorf("after the backup's end the deleted thread's text is on disk %d times", n)
	}
}

// erase clears what a page holds outside its cells, whoever left it there:
// a copy in the gap between the cell pointers and the cells (as a page
// split or merge leaves one) and a cell freed without secure_delete (as a
// write before this change left one).
func TestErasureClearsUnusedSpace(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	ids := seedThreads(t, s, seeded{"keep", op}, seeded{"gone", op})
	const inGap, inFreeBlock = "platypusgap8812", "dingofree9923"

	// A cell freed without secure_delete: the kept thread's message is
	// rewritten shorter, the old text left in the freed space.
	// It starts long, so the short one that replaces it covers only the
	// end of the space it frees.
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_message SET content = ? WHERE thread_id = ? AND seq = 1`,
		inFreeBlock+strings.Repeat(" padding", 60), ids["keep"]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_message SET content = 'short' WHERE thread_id = ? AND seq = 1`, ids["keep"]); err != nil {
		t.Fatal(err)
	}
	// A copy in a kept page's gap, written last: an insert takes space
	// from the gap.
	plantInGap(t, s, "agent_message", inGap)
	s.ScrubCheckpoint(ctx)
	for _, word := range []string{inGap, inFreeBlock} {
		if onDisk(t, s, word) == 0 {
			t.Fatalf("%s is not on disk: the check below would prove nothing", word)
		}
	}

	if err := s.DeleteThread(ctx, op, ids["gone"]); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{inGap, inFreeBlock} {
		if n := onDisk(t, s, word); n != 0 {
			t.Errorf("%s is on disk %d times after an erasure", word, n)
		}
	}
	if err := s.integrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	if view, err := s.GetThread(ctx, op, ids["keep"]); err != nil || len(view.Messages) != 15 || view.Messages[0].Content != "short" {
		t.Fatalf("kept thread after the erasure: %v %+v", err, view)
	}
}

// plantInGap writes word into the gap between the cell pointers and the
// cells of one of table's leaf pages, where a page split or merge leaves
// copies of moved rows.
func plantInGap(t *testing.T, s *Store, table, word string) {
	t.Helper()
	ctx := t.Context()
	var pgno int64
	var page []byte
	rows, err := s.db.QueryContext(ctx, `SELECT d.pgno, d.data FROM dbstat s JOIN sqlite_dbpage d ON d.pgno = s.pageno
		WHERE s.name = ? AND s.pagetype = 'leaf'`, table)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&pgno, &data); err != nil {
			t.Fatal(err)
		}
		cells, content := int(data[3])<<8|int(data[4]), int(data[5])<<8|int(data[6])
		if gap := 8 + 2*cells; content-gap > 2*len(word) {
			copy(data[gap+len(word)/2:], word)
			page = data
			break
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if page == nil {
		t.Fatalf("no %s leaf page has room in its gap", table)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sqlite_dbpage SET data = ? WHERE pgno = ?`, page, pgno); err != nil {
		t.Fatal(err)
	}
}

// clearPage zeroes a page's gap and free-block bodies and nothing else,
// reads an interior page's children, and refuses a layout it cannot trust.
func TestClearPage(t *testing.T) {
	put16 := func(p []byte, at, v int) { p[at], p[at+1] = byte(v>>8), byte(v) }
	put32 := func(p []byte, at, v int) {
		for i := range 4 {
			p[at+i] = byte(v >> (24 - 8*i))
		}
	}
	// leaf builds a 512-byte table leaf: two cells at 400 and 460, a free
	// block at 440 (20 bytes) between them, junk everywhere unused.
	leaf := func(hdr int) []byte {
		p := bytes.Repeat([]byte{'J'}, 512)
		p[hdr] = 13
		put16(p, hdr+1, 440) // first free block
		put16(p, hdr+3, 2)   // cells
		put16(p, hdr+5, 400) // content start
		p[hdr+7] = 0
		put16(p, hdr+8, 400)
		put16(p, hdr+10, 460)
		put16(p, 440, 0)  // no next block
		put16(p, 442, 20) // its size
		return p
	}
	for _, hdr := range []int{0, 100} {
		p := leaf(hdr)
		want := append([]byte(nil), p...)
		for i := hdr + 12; i < 400; i++ {
			want[i] = 0
		}
		for i := 444; i < 460; i++ {
			want[i] = 0
		}
		children, changed, err := clearPage(p, hdr == 100)
		if err != nil || !changed || children != nil {
			t.Fatalf("leaf at %d: %v %v %v", hdr, children, changed, err)
		}
		if !bytes.Equal(p, want) {
			t.Errorf("leaf at %d: cleared the wrong bytes", hdr)
		}
		if _, changed, _ := clearPage(p, hdr == 100); changed {
			t.Errorf("leaf at %d: a cleared page changed again", hdr)
		}
	}

	// An interior page: its children are the cells' left pointers and the
	// right-most pointer.
	p := bytes.Repeat([]byte{'J'}, 512)
	p[0] = 5
	put16(p, 1, 0)
	put16(p, 3, 2)
	put16(p, 5, 480)
	put32(p, 8, 9) // right-most child
	put16(p, 12, 480)
	put16(p, 14, 496)
	put32(p, 480, 7)
	put32(p, 496, 8)
	children, _, err := clearPage(p, false)
	if err != nil || !reflect.DeepEqual(children, []int64{7, 8, 9}) {
		t.Fatalf("interior: %v %v", children, err)
	}

	bad := map[string]func(p []byte){
		"not a b-tree page":         func(p []byte) { p[0] = 1 },
		"pointers past the content": func(p []byte) { put16(p, 3, 200) },
		"content past the page":     func(p []byte) { put16(p, 5, 600) },
		"free block before content": func(p []byte) { put16(p, 1, 300) },
		"free block past the page":  func(p []byte) { put16(p, 442, 100) },
		"free blocks out of order":  func(p []byte) { put16(p, 440, 420) },
		"free block smaller than 4": func(p []byte) { put16(p, 442, 2) },
	}
	for name, spoil := range bad {
		p := leaf(0)
		spoil(p)
		before := append([]byte(nil), p...)
		if _, _, err := clearPage(p, false); !errors.Is(err, errPageLayout) {
			t.Errorf("%s: %v, want errPageLayout", name, err)
		}
		if !bytes.Equal(p, before) {
			t.Errorf("%s: a refused page was changed", name)
		}
	}
}
