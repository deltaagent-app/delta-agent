package orchestrator

import (
	"os"
	"testing"

	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/userauth"
)

// TestMain takes out of every test what only costs time: production's holds
// and poll intervals, and its password and key hashing.
func TestMain(m *testing.M) {
	newTimings = shortTimings
	userauth.SetTestIterations(1000)
	secretbox.SetTestKDFIterations(1000)
	code := m.Run()
	removeGitTemplate()
	os.Exit(code)
}

// shortTimings are the default timings with the holds and polls around prompts,
// dialogs and transcripts a fifth as long. The ratios between them stay as
// they are. The quiet times of the loops (follow-ups, plans, bake-offs) stay
// long: tests drive those passes themselves, and a loop that woke up in the
// middle would take part. A test that needs another value sets it on
// o.timing before o starts a task, or newTimings before New when a loop
// reads it.
func shortTimings() timings {
	const scale = 5
	t := defaultTimings()
	t.resubmitGrace /= scale
	t.promptRecoveryPoll /= scale
	t.screenSettleQuiet /= scale
	t.screenSettleMax /= scale
	t.screenSettlePoll /= scale
	t.promptLeftHold /= scale
	t.briefLostHold /= scale
	t.tailTick /= scale
	t.dialogPoll /= scale
	t.answerPoll /= scale
	t.noteSettle /= scale
	t.turnStartPoll /= scale
	t.transcriptPoll /= scale
	t.transcriptSlowPoll /= scale
	t.turnEndWait /= scale
	t.turnEndPoll /= scale
	return t
}

// withTimings has orchestrators made from now on in t start with changed
// timings, for a value that a loop reads from the start.
func withTimings(t *testing.T, change func(*timings)) {
	t.Helper()
	old := newTimings
	newTimings = func() timings {
		v := old()
		change(&v)
		return v
	}
	t.Cleanup(func() { newTimings = old })
}
