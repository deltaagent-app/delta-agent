package scratchpad

import (
	"testing"
	"time"
)

// testWaitBound bounds how long a test waits for work running in another
// goroutine or process before it reports the work stuck. It is a copy of the
// orchestrator test helper of the same name: no fixed duration is safe under
// -race on a loaded machine, so the bound is the time left before the test
// binary's own -timeout, less a tenth for the failure report. Every wait still
// returns as soon as its signal arrives.
func testWaitBound(t *testing.T) time.Duration {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		return time.Hour // -timeout 0 sets no deadline to stay under
	}
	left := time.Until(deadline)
	return left - left/10
}
